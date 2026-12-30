package review

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"saturnus/internal/store"
)

// enqueueCapture records jobs routed through the job sink so tests can assert a
// review was re-queued exactly once.
type enqueueCapture struct {
	jobs map[string]int
}

func (c *enqueueCapture) notify(kind, id string) {
	c.jobs[kind+" "+id]++
}

func refreshRequeueStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func refreshRequeueReview(t *testing.T, st *store.Store, id, status, head string) {
	t.Helper()
	thread, err := st.GetOrCreateReviewThread("oc_c", "om_1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateReview(store.ReviewRequest{
		ID: id, ThreadID: thread.ID, Status: status,
		PRURL: "https://github.com/a/b/pull/1", Repo: "a/b", PRNumber: 1,
		RequesterOpenID: "ou_me", HeadCommit: head, SessionID: "ses_1",
		Verdict: "lgtm", Summary: "stale summary", ResultText: "stale result",
		Error: "stale error", CompletedAt: time.Unix(100, 0),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshAutoRequeuesOutdatedReview(t *testing.T) {
	st := refreshRequeueStore(t)
	refreshRequeueReview(t, st, "rvw_rq", "succeeded", "oldhead")
	svc := New(st, &fakeLark{}, Config{
		Enabled:             true,
		AllowedUsers:        []string{"ou_me"},
		GHCli:               fakeGHRefresh(t, "OPEN", "[]"),
		AutoRequeueOutdated: true,
	})
	captured := &enqueueCapture{jobs: map[string]int{}}
	svc.SetJobSink(captured.notify)

	req, res, err := svc.Refresh("rvw_rq", MessageContext{SenderOpenID: "ou_me"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Requeued {
		t.Fatalf("expected Requeued result, got %+v", res)
	}
	if req.Status != "pending" {
		t.Fatalf("status = %q, want pending", req.Status)
	}
	if req.RetryReason != "auto-requeued after refresh; PR head changed" {
		t.Fatalf("retry_reason = %q", req.RetryReason)
	}
	if req.HeadCommit != "oldhead" || req.PrHeadCommit != "abc123" {
		t.Fatalf("heads = %q/%q, want oldhead/abc123", req.HeadCommit, req.PrHeadCommit)
	}
	if req.SessionID != "ses_1" {
		t.Fatalf("session = %q, want ses_1 (resumed conversation)", req.SessionID)
	}
	if req.ResultText != "" || req.Error != "" || req.Verdict != "" || req.Summary != "" || !req.CompletedAt.IsZero() || !req.CommentsPostedAt.IsZero() {
		t.Fatalf("run fields not cleared: %+v", req)
	}
	if req.RefreshedAt.IsZero() {
		t.Fatal("refreshed_at not recorded")
	}
	if captured.jobs["review rvw_rq"] != 1 {
		t.Fatalf("expected exactly one re-queue, got %+v", captured.jobs)
	}

	// The persisted row must match: sync columns via SaveReviewSync and the
	// cleared run fields via UpdateReview.
	saved, err := st.GetReview("rvw_rq")
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != "pending" || saved.RetryReason != req.RetryReason || saved.PrHeadCommit != "abc123" {
		t.Fatalf("persisted sync fields mismatch: %+v", saved)
	}
	if saved.ResultText != "" || saved.Error != "" || saved.Verdict != "" || saved.Summary != "" || !saved.CompletedAt.IsZero() || !saved.CommentsPostedAt.IsZero() {
		t.Fatalf("persisted run fields not cleared: %+v", saved)
	}
}

func TestRefreshAutoRequeuesFailedReview(t *testing.T) {
	st := refreshRequeueStore(t)
	refreshRequeueReview(t, st, "rvw_rqf", "failed", "oldhead")
	svc := New(st, &fakeLark{}, Config{
		Enabled:             true,
		AllowedUsers:        []string{"ou_me"},
		GHCli:               fakeGHRefresh(t, "OPEN", "[]"),
		AutoRequeueOutdated: true,
	})
	captured := &enqueueCapture{jobs: map[string]int{}}
	svc.SetJobSink(captured.notify)

	req, res, err := svc.Refresh("rvw_rqf", MessageContext{SenderOpenID: "ou_me"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Requeued || req.Status != "pending" || req.Error != "" {
		t.Fatalf("failed review not requeued and cleared: %+v %+v", req, res)
	}
	if captured.jobs["review rvw_rqf"] != 1 {
		t.Fatalf("expected one re-queue, got %+v", captured.jobs)
	}
}

func TestRefreshDoesNotRequeueUpToDateReview(t *testing.T) {
	st := refreshRequeueStore(t)
	refreshRequeueReview(t, st, "rvw_cur", "succeeded", "abc123")
	svc := New(st, &fakeLark{}, Config{
		Enabled:             true,
		AllowedUsers:        []string{"ou_me"},
		GHCli:               fakeGHRefresh(t, "OPEN", "[]"),
		AutoRequeueOutdated: true,
	})
	captured := &enqueueCapture{jobs: map[string]int{}}
	svc.SetJobSink(captured.notify)

	req, res, err := svc.Refresh("rvw_cur", MessageContext{SenderOpenID: "ou_me"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Requeued {
		t.Fatalf("up-to-date review must not be requeued: %+v", res)
	}
	if req.Status != "succeeded" {
		t.Fatalf("status = %q, want succeeded", req.Status)
	}
	if len(captured.jobs) != 0 {
		t.Fatalf("no job expected, got %+v", captured.jobs)
	}
}

func TestRefreshAutoRequeueDisabledByFlag(t *testing.T) {
	st := refreshRequeueStore(t)
	refreshRequeueReview(t, st, "rvw_off", "succeeded", "oldhead")
	// AutoRequeueOutdated zero value (false) keeps the historical contract:
	// refresh records the new head and marks OUTDATED but never queues.
	svc := New(st, &fakeLark{}, Config{
		Enabled:      true,
		AllowedUsers: []string{"ou_me"},
		GHCli:        fakeGHRefresh(t, "OPEN", "[]"),
	})
	captured := &enqueueCapture{jobs: map[string]int{}}
	svc.SetJobSink(captured.notify)

	req, res, err := svc.Refresh("rvw_off", MessageContext{SenderOpenID: "ou_me"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Requeued || req.Status != "succeeded" || !ReviewOutdated(req) {
		t.Fatalf("flag off must keep succeeded/OUTDATED without requeue: %+v %+v", req, res)
	}
	if len(captured.jobs) != 0 {
		t.Fatalf("no job expected, got %+v", captured.jobs)
	}
}

func TestRefreshAutoRequeueSkipsPendingAndArchived(t *testing.T) {
	st := refreshRequeueStore(t)
	refreshRequeueReview(t, st, "rvw_pend", "pending", "oldhead")
	refreshRequeueReview(t, st, "rvw_arch", "succeeded", "oldhead")
	svc := New(st, &fakeLark{}, Config{
		Enabled:             true,
		AllowedUsers:        []string{"ou_me"},
		GHCli:               fakeGHRefresh(t, "OPEN", "[]"),
		AutoRequeueOutdated: true,
	})
	captured := &enqueueCapture{jobs: map[string]int{}}
	svc.SetJobSink(captured.notify)

	if _, _, err := svc.Refresh("rvw_pend", MessageContext{SenderOpenID: "ou_me"}); !errors.Is(err, ErrSyncDeferred) {
		t.Fatalf("pending refresh must defer, got %v", err)
	}
	// A merged/closed PR archives the review instead of requeueing it.
	merged := New(st, &fakeLark{}, Config{
		Enabled:             true,
		AllowedUsers:        []string{"ou_me"},
		GHCli:               fakeGHRefresh(t, "MERGED", "[]"),
		AutoRequeueOutdated: true,
	})
	req, res, err := merged.Refresh("rvw_arch", MessageContext{SenderOpenID: "ou_me"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Requeued || req.Status != "archived" {
		t.Fatalf("archived review must not be requeued: %+v %+v", req, res)
	}
	if len(captured.jobs) != 0 {
		t.Fatalf("no job expected, got %+v", captured.jobs)
	}
}

// TestSyncPRAutoRequeuesOutdatedReview covers the Tasks background refresh
// path: SyncPR feeds pre-fetched metadata into the same syncReview.
func TestSyncPRAutoRequeuesOutdatedReview(t *testing.T) {
	st := refreshRequeueStore(t)
	refreshRequeueReview(t, st, "rvw_syncrq", "succeeded", "oldhead")
	svc := New(st, &fakeLark{}, Config{
		Enabled:             true,
		GHCli:               fakeGHRefresh(t, "OPEN", "[]"),
		AutoRequeueOutdated: true,
	})
	captured := &enqueueCapture{jobs: map[string]int{}}
	svc.SetJobSink(captured.notify)

	err := svc.SyncPR(context.Background(), "a/b", 1, PRInfo{State: "OPEN", HeadCommit: "abc123"})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := st.GetReview("rvw_syncrq")
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != "pending" || saved.RetryReason != "auto-requeued after refresh; PR head changed" {
		t.Fatalf("SyncPR did not requeue: %+v", saved)
	}
	if captured.jobs["review rvw_syncrq"] != 1 {
		t.Fatalf("expected one re-queue, got %+v", captured.jobs)
	}
}

// TestScheduledSweepAutoRequeuesOutdatedReview covers the periodic review
// sweep: refreshAll with delegateToTasks still auto-requeues standalone
// reviews whose head moved.
func TestScheduledSweepAutoRequeuesOutdatedReview(t *testing.T) {
	st := refreshRequeueStore(t)
	refreshRequeueReview(t, st, "rvw_sweep", "succeeded", "oldhead")
	svc := New(st, &fakeLark{}, Config{
		Enabled:             true,
		GHCli:               fakeGHRefresh(t, "OPEN", "[]"),
		Repos:               map[string]string{"a/b": "checkout"},
		AutoRequeueOutdated: true,
	})
	captured := &enqueueCapture{jobs: map[string]int{}}
	svc.SetJobSink(captured.notify)

	reqs, results, err := svc.refreshAll(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !results[0].Requeued || reqs[0].Status != "pending" {
		t.Fatalf("sweep did not requeue: reqs=%+v results=%+v", reqs, results)
	}
	if captured.jobs["review rvw_sweep"] != 1 {
		t.Fatalf("expected one re-queue, got %+v", captured.jobs)
	}
}

func TestFormatRefreshResultRendersRequeue(t *testing.T) {
	st := refreshRequeueStore(t)
	refreshRequeueReview(t, st, "rvw_fmt", "succeeded", "oldhead")
	svc := New(st, &fakeLark{}, Config{
		Enabled:             true,
		AllowedUsers:        []string{"ou_me"},
		GHCli:               fakeGHRefresh(t, "OPEN", "[]"),
		AutoRequeueOutdated: true,
	})
	req, res, err := svc.Refresh("rvw_fmt", MessageContext{SenderOpenID: "ou_me"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Requeued {
		t.Fatalf("expected requeue: %+v", res)
	}
	text := svc.FormatRefreshResult(req, res)
	if !strings.Contains(text, "auto-requeued (PR head moved)") || !strings.Contains(text, "status=pending") {
		t.Fatalf("refresh reply missing requeue marker: %q", text)
	}
	// The sweep formatting renders the marker on the per-review line too.
	all := svc.FormatRefreshAll([]store.ReviewRequest{req}, []RefreshResult{res})
	if !strings.Contains(all, "requeued") {
		t.Fatalf("refresh-all reply missing requeue marker: %q", all)
	}
}
