package review

import (
	"context"
	"errors"
	"time"

	"saturnus/internal/store"
)

// refreshAll shares the same per-review error handling for manual and scheduled
// sweeps. Only the scheduler delegates PRs to an enabled Tasks poller.
func (s *Service) refreshAll(ctx context.Context, delegateToTasks bool) ([]store.ReviewRequest, []RefreshResult, error) {
	candidates, err := s.store.ReviewRefreshCandidates(ctx)
	if err != nil {
		return nil, nil, err
	}
	reqs := make([]store.ReviewRequest, 0, len(candidates))
	results := make([]RefreshResult, 0, len(candidates))
	for _, r := range candidates {
		if err := ctx.Err(); err != nil {
			return reqs, results, err
		}
		req := store.ReviewRequest{ID: r.ID, Repo: r.Repo, PRNumber: r.PRNumber, Status: r.Status}
		var res RefreshResult
		_, whitelisted := s.cfg.Repos[r.Repo]
		switch {
		case r.Status == "pending" || r.Status == "reviewing":
			res.Skipped = r.Status
		case delegateToTasks && r.ActiveTask && whitelisted:
			res.Skipped = "scheduled by Tasks"
		default:
			updated, result, err := s.refreshOne(ctx, r.ID, true)
			switch {
			case errors.Is(err, ErrSyncDeferred):
				// A concurrent writer may have won the final conditional update.
				// Do not report uncommitted changes as successful.
				res.Skipped = "running or changed during refresh"
			case err != nil:
				res.Error = err.Error()
			default:
				req, res = updated, result
			}
		}
		reqs = append(reqs, req)
		results = append(results, res)
	}
	return reqs, results, ctx.Err()
}

func refreshCounts(results []RefreshResult) (refreshed, skipped, failed int) {
	for _, r := range results {
		switch {
		case r.Skipped != "":
			skipped++
		case r.Error != "":
			failed++
		default:
			refreshed++
		}
	}
	return
}

// StartRefresh runs immediately, then waits a full interval after each sweep.
// The returned stop function cancels in-flight lookups and joins the scheduler.
func (s *Service) StartRefresh(parent context.Context, interval time.Duration, taskRefreshEnabled bool) func() {
	if !s.cfg.Enabled || interval <= 0 {
		return func() {}
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			reqs, results, err := s.refreshAll(ctx, taskRefreshEnabled)
			if ctx.Err() != nil {
				return
			}
			for i, r := range results {
				if r.Error != "" {
					logf("refresh review=%s error=%s", reqs[i].ID, r.Error)
				}
			}
			ok, skipped, failed := refreshCounts(results)
			logf("refresh sweep refreshed=%d skipped=%d failed=%d error=%v", ok, skipped, failed, err)
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}
