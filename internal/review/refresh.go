package review

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"saturnus/internal/lark"
	"saturnus/internal/store"
)

var ErrSyncDeferred = errors.New("review synchronization deferred while record is changing or running")

// SyncPR is the server-internal refresh capability. It never queues a review and
// uses already fetched GitHub metadata; sender checks remain on Refresh.
func (s *Service) SyncPR(ctx context.Context, repo string, num int, info PRInfo) error {
	if !s.cfg.Enabled {
		return nil
	}
	req, err := s.store.GetReviewByPR(repo, num)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, result, err := s.syncReview(ctx, req, info)
	if err != nil {
		return err
	}
	if result.Error != "" {
		return errors.New(result.Error)
	}
	return nil
}

func (s *Service) refreshOne(parent context.Context, id string, activeOnly bool) (store.ReviewRequest, RefreshResult, error) {
	ctx, cancel := context.WithTimeout(parent, time.Minute)
	defer cancel()
	req, err := s.store.GetReview(id)
	if err != nil {
		return req, RefreshResult{}, err
	}
	if req.Status == "pending" || req.Status == "reviewing" || (activeOnly && req.Status == "archived") {
		return req, RefreshResult{}, ErrSyncDeferred
	}
	info := ResolvePRInfo(ctx, s.cfg.GHCli, req.Repo, req.PRNumber)
	if err := ctx.Err(); err != nil {
		return req, RefreshResult{}, err
	}
	return s.syncReview(ctx, req, info)
}

func (s *Service) syncReview(ctx context.Context, snapshot store.ReviewRequest, info PRInfo) (store.ReviewRequest, RefreshResult, error) {
	id := snapshot.ID
	result := RefreshResult{PRState: info.State}
	unlock, err := s.syncLocks.Lock(ctx, id)
	if err != nil {
		return store.ReviewRequest{}, result, err
	}
	defer unlock()
	req, err := s.store.GetReview(id)
	if err != nil {
		return req, result, err
	}
	// The GitHub lookup runs outside the lock. Discard stale metadata if
	// another refresh or a worker changed the record while it was in flight.
	if req.Status == "pending" || req.Status == "reviewing" || !req.UpdatedAt.Equal(snapshot.UpdatedAt) {
		return req, result, ErrSyncDeferred
	}
	if info.State != "OPEN" && info.State != "MERGED" && info.State != "CLOSED" {
		result.Error = "cannot resolve PR state (is gh configured?)"
		return req, result, nil
	}
	before := req
	if info.HeadCommit != "" {
		req.PrHeadCommit = info.HeadCommit
	}
	if info.Title != "" {
		req.Title = info.Title
	}
	if info.BaseBranch != "" {
		req.BaseBranch = info.BaseBranch
	}
	switch info.State {
	case "MERGED", "CLOSED":
		if req.Status != "archived" {
			req.Status = "archived"
			req.ArchivedAt = time.Now().UTC()
			result.Archived = true
		}
		if req.TaskID != "" && s.lark.Enabled() {
			task, err := s.lark.GetTaskContext(ctx, req.TaskID)
			if err != nil {
				result.Error = "load task: " + err.Error()
			} else if !task.Completed {
				if err := s.lark.UpdateTaskContext(ctx, req.TaskID, lark.UpdateTaskInput{Completed: boolPtr(true)}); err != nil {
					result.Error = "complete task: " + err.Error()
				} else {
					result.TaskCompleted = true
				}
			}
		}
	case "OPEN":
		if req.Status == "archived" {
			req.Status = "succeeded"
			req.ArchivedAt = time.Time{}
			result.Unarchived = true
		}
		if req.TaskID != "" && s.lark.Enabled() {
			s.syncReviewsToTask(&req, &result, ctx)
		}
	}
	if result.Error == "" {
		req.RefreshedAt = time.Now().UTC()
	}
	if s.cfg.AutoRequeueOutdated && result.Error == "" && ReviewOutdated(req) &&
		(req.Status == "succeeded" || req.Status == "failed") {
		// The PR head moved since the last run. Automatically re-queue the
		// review instead of leaving it OUTDATED until someone manually triggers
		// a retry, so a refresh alone keeps the review current. The session is
		// kept so the new run resumes the same tool conversation, mirroring
		// retryFinished. Every completed run sets both heads to the reviewed
		// commit, so only a later PR push can re-trigger this.
		req.Status = "pending"
		req.ResultText, req.Error = "", ""
		req.Verdict, req.Summary = "", ""
		req.CompletedAt = time.Time{}
		req.CommentsPostedAt = time.Time{}
		req.RetryReason = "auto-requeued after refresh; PR head changed"
		result.Requeued = true
	}
	// Checkpoint local state after a cancelled remote call; shutdown waits for it.
	checkpoint, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	saved, err := s.store.SaveReviewSync(checkpoint, before, req, info.State)
	if err != nil {
		return req, result, err
	}
	if !saved {
		return req, result, ErrSyncDeferred
	}
	if result.Requeued {
		// SaveReviewSync only owns sync columns; persist the requeue reset of
		// the run fields under the same per-review lock (retryFinished does the
		// same) so listings and describe cards do not show stale verdict or
		// completion data for a pending review.
		if _, err := s.store.UpdateReview(req); err != nil {
			return req, result, err
		}
	}
	req, err = s.store.GetReview(id)
	if err != nil {
		return req, result, err
	}
	if result.Requeued {
		// Only enqueue after the pending state was durably saved; a deferred
		// CAS means another writer won, so no job is started here.
		s.enqueue("review", req.ID)
	}
	return req, result, err
}

// reviewMarker survives a remote-success/local-save-failure retry. Legacy fake
// payloads without IDs use a deterministic content digest.
func reviewMarker(r PRReview) string {
	if r.ID != 0 {
		return fmt.Sprintf("[github-review:%d]", r.ID)
	}
	digest := sha256.Sum256([]byte(r.User + "\x00" + r.State + "\x00" + r.SubmittedAt + "\x00" + r.Body))
	return fmt.Sprintf("[github-review:%x]", digest[:12])
}

func (s *Service) syncReviewsToTask(req *store.ReviewRequest, result *RefreshResult, ctx context.Context) {
	reviews, err := FetchPRReviews(ctx, s.cfg.GHCli, req.Repo, req.PRNumber)
	if err != nil {
		result.Error = "PR reviews: " + err.Error()
		return
	}
	// IDs break timestamp ties; include the watermark timestamp to avoid losing
	// reviews submitted within the same second after a partial append.
	for _, r := range reviews {
		if _, err := time.Parse(time.RFC3339, r.SubmittedAt); err != nil {
			result.Error = "PR review has invalid submitted_at"
			return
		}
	}
	sort.SliceStable(reviews, func(i, j int) bool {
		a, _ := time.Parse(time.RFC3339, reviews[i].SubmittedAt)
		b, _ := time.Parse(time.RFC3339, reviews[j].SubmittedAt)
		if a.Equal(b) {
			return reviews[i].ID < reviews[j].ID
		}
		return a.Before(b)
	})

	existing, err := s.store.ReviewCommentKeys(ctx, req.ID)
	if err != nil {
		result.Error = "load synced reviews: " + err.Error()
		return
	}
	if len(reviews) == 0 && len(existing) == 0 {
		return
	}

	task, err := s.lark.GetTaskContext(ctx, req.TaskID)
	if err != nil {
		result.Error = "load task: " + err.Error()
		return
	}

	// Persist every fetched review into the durable store (source of truth).
	// Reviews already stored (by key) are skipped, so a retry after a
	// remote-success/local-save-failure never duplicates. NewReviews counts
	// only reviews that are both new to the store and at/after the watermark.
	var toSave []store.ReviewComment
	newest := req.TaskSyncedAt
	for _, r := range reviews {
		t, _ := time.Parse(time.RFC3339, r.SubmittedAt)
		key := reviewMarker(r)
		if existing[key] {
			if t.After(newest) {
				newest = t
			}
			continue
		}
		toSave = append(toSave, store.ReviewComment{
			Key:            key,
			GithubReviewID: r.ID,
			User:           r.User,
			State:          r.State,
			Body:           r.Body,
			SubmittedAt:    t,
		})
		if !t.Before(req.TaskSyncedAt) {
			result.NewReviews++
		}
		if t.After(newest) {
			newest = t
		}
	}
	if len(toSave) > 0 {
		if _, err := s.store.SaveReviewComments(ctx, req.ID, toSave); err != nil {
			result.Error = "save review comments: " + err.Error()
			return
		}
	}

	// Rebuild the task description as a bounded, rotating summary of the
	// newest stored reviews. Older entries rotate out of the description but
	// stay in the durable store, so a full description no longer blocks sync.
	desc, err := s.buildTaskDescription(ctx, req.ID, task.Description)
	if err != nil {
		result.Error = "load review comments: " + err.Error()
		return
	}
	if desc != task.Description {
		desc = strings.TrimSpace(desc)
		if err := s.lark.UpdateTaskContext(ctx, req.TaskID, lark.UpdateTaskInput{Description: &desc}); err != nil {
			result.Error = joinErrors(result.Error, "update task: "+err.Error())
			result.NewReviews = 0
			return
		}
		result.TaskUpdated = true
	}
	req.TaskSyncedAt = newest
}

// buildTaskDescription renders the bounded task description from the durable
// review log: the non-review base prefix (everything before the first synced
// review marker) plus the newest review comments that fit within the Feishu
// description limit. When the limit is reached, the oldest entries rotate out
// of the description while staying in the store.
func (s *Service) buildTaskDescription(ctx context.Context, reviewID, current string) (string, error) {
	comments, err := s.store.ListReviewComments(ctx, reviewID)
	if err != nil {
		return "", err
	}
	base := reviewLogBase(current)
	entries := make([]string, 0, len(comments))
	total := utf8.RuneCountInString(base)
	for _, c := range comments {
		e := reviewEntryText(c)
		entries = append(entries, e)
		total += utf8.RuneCountInString(e)
	}
	for total > lark.TaskDescriptionMaxRunes && len(entries) > 0 {
		total -= utf8.RuneCountInString(entries[0])
		entries = entries[1:]
	}
	return strings.TrimSpace(base + strings.Join(entries, "")), nil
}

// reviewLogBase returns the non-review prefix of a task description: the text
// before the first synced-review marker, or the whole description when no
// reviews have been synced yet.
func reviewLogBase(desc string) string {
	if i := strings.Index(desc, "[github-review:"); i >= 0 {
		return strings.TrimSpace(desc[:i])
	}
	return strings.TrimSpace(desc)
}

// reviewEntryText renders one stored review comment as a description entry,
// matching the legacy append format.
func reviewEntryText(c store.ReviewComment) string {
	return fmt.Sprintf("\n\n%s [review] %s (%s) %s\n%s", c.Key, c.User, c.State, c.SubmittedAt.Format(time.RFC3339), truncate(strings.TrimSpace(c.Body), 500))
}
