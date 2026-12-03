package reviewworker

import (
	"context"
	"errors"
	"log"

	"saturnus/internal/review"
	"saturnus/internal/workerproto"
)

func (w *Worker) cleanSessions(ctx context.Context, batch []workerproto.ReviewCleanup) {
	// Keep cleanup processes serial even if an expired lease is redelivered.
	w.cleanupMu.Lock()
	defer w.cleanupMu.Unlock()
	byRepo := make(map[string][]workerproto.ReviewCleanup)
	for _, item := range batch {
		byRepo[item.Repo] = append(byRepo[item.Repo], item)
	}
	for repo, items := range byRepo {
		dir := w.cfg.Repos[repo]
		var sessions map[string][]string
		var listErr error
		if dir == "" {
			listErr = errors.New("checkout is not configured on this worker")
		} else {
			sessions, listErr = review.ListReviewSessionIDs(ctx, w.cfg.Tool, dir)
		}
		for _, item := range items {
			if ctx.Err() != nil {
				return
			}
			result := workerproto.SessionCleanupResult{Pass: item.Pass}
			err := listErr
			w.mu.Lock()
			_, busy := w.inFlight[item.ReviewID]
			w.mu.Unlock()
			if busy {
				err = errors.New("review is running on this worker")
			} else if err == nil {
				for _, sessionID := range sessions[item.ReviewID] {
					if err = review.DeleteSession(ctx, w.cfg.Tool, dir, sessionID); err != nil {
						break
					}
					result.Deleted++
				}
			}

			if err != nil {
				result.Error = err.Error()
			}
			if err := w.send(workerproto.NewFrame(workerproto.EvSessionCleaned, item.ReviewID, result)); err != nil {
				log.Printf("report session cleanup for %s: %v", item.ReviewID, err)
				return
			}
		}
	}
}
