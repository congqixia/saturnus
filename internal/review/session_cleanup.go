package review

import (
	"context"
	"errors"
	"fmt"
	"time"

	"saturnus/internal/store"
)

// QueueSessionCleanups uses the same per-review lock as Act, Retry and PR
// refresh, including the check for pending reactions and the binding detach.
func (s *Service) QueueSessionCleanups(ctx context.Context, target string) (int64, error) {
	if !s.cfg.Enabled {
		return 0, errors.New("PR review is disabled")
	}
	candidates, err := s.store.CleanupReviews(ctx, target)
	if err != nil {
		return 0, err
	}
	if target != "all" && len(candidates) == 0 {
		return 0, store.ErrNotFound
	}
	var total int64
	var firstErr error
	for _, r := range candidates {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		if r.Status != "archived" {
			if target != "all" {
				return 0, errors.New("cleanup requires an archived review and a merged PR")
			}
			continue
		}
		state := r.PRState
		if state == "" || state == "OPEN" {
			checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			state = ResolvePRInfo(checkCtx, s.cfg.GHCli, r.Repo, r.Number).State
			cancel()
			if state == "" {
				if firstErr == nil {
					firstErr = fmt.Errorf("could not verify merge state for %s#%d", r.Repo, r.Number)
				}
				continue
			}
		}
		unlock, err := s.syncLocks.Lock(ctx, r.ID)
		if err != nil {
			return total, err
		}
		n, err := s.store.QueueReviewSessionCleanups(ctx, r.ID, state, target != "all")
		unlock()
		if err != nil {
			if errors.Is(err, store.ErrNotPending) && target == "all" {
				continue
			}
			return total, fmt.Errorf("queue cleanup for %s: %w", r.ID, err)
		}
		if state != "MERGED" && target != "all" {
			return 0, fmt.Errorf("PR %s#%d is %s; cleanup requires MERGED", r.Repo, r.Number, state)
		}
		total += n
	}
	return total, firstErr
}

func (s *Service) RequestSessionCleanup(ctx context.Context, target, sender string) (int64, error) {
	if !s.isReviewer(sender) {
		return 0, errors.New("sender is not the reviewer")
	}
	return s.QueueSessionCleanups(ctx, target)
}
