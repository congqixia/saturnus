package store

import (
	"context"
	"time"

	"saturnus/internal/workerproto"
)

// Include historical executors even when a run never reported its session ID.
const cleanupOwners = `SELECT id AS review_id, worker_id FROM review_requests
 UNION ALL SELECT review_id, worker_id FROM review_runs
 UNION ALL SELECT review_id, worker_id FROM review_reactions`

const cleanupWorkers = `SELECT b.review_id,b.worker_id FROM (` + cleanupOwners + `) b
 JOIN agents a ON a.id=b.worker_id AND a.role='review-worker'
 WHERE json_extract(a.capabilities,'$.session_cleanup')=1`

type CleanupReview struct {
	ID, Repo        string
	Number          int
	Status, PRState string
}

func (s *Store) CleanupReviews(ctx context.Context, target string) ([]CleanupReview, error) {
	// A stored MERGED observation is final. Older reviews may only have a PR
	// monitor or task snapshot, or may need their state backfilled from gh.
	query := `SELECT r.id,r.repo,r.pr_number,r.status,
 CASE WHEN p.state='MERGED' OR EXISTS(SELECT 1 FROM task_prs t WHERE t.repo=r.repo COLLATE NOCASE AND t.pr_number=r.pr_number AND t.pr_state='MERGED')
 THEN 'MERGED' ELSE r.pr_state END
 FROM review_requests r LEFT JOIN pull_requests p ON p.repo=r.repo AND p.number=r.pr_number`
	var args []any
	if target == "all" {
		query += ` WHERE r.status='archived' AND r.id IN (SELECT review_id FROM (` + cleanupWorkers + `
 EXCEPT SELECT review_id,worker_id FROM review_session_cleanups))`
	} else {
		query += ` WHERE r.id=?`
		args = append(args, target)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var reviews []CleanupReview
	for rows.Next() {
		var r CleanupReview
		if err := rows.Scan(&r.ID, &r.Repo, &r.Number, &r.Status, &r.PRState); err != nil {
			return nil, err
		}
		reviews = append(reviews, r)
	}
	return reviews, rows.Err()
}

// QueueReviewSessionCleanups detaches the live binding in the same transaction
// as scheduling its deletion. Follow-up actions cannot resume a retired session.
func (s *Store) QueueReviewSessionCleanups(ctx context.Context, id, prState string, retryCompleted bool) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer rollback(tx)
	// Persist the observed state for legacy archives, including unmerged closures.
	if prState != "MERGED" && prState != "CLOSED" && prState != "OPEN" {
		return 0, ErrNotPending
	}
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM review_requests WHERE id=?`, id).Scan(&status); err != nil {
		return 0, err
	}
	if status != "archived" {
		return 0, ErrNotPending
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_requests SET pr_state=? WHERE id=? AND pr_state!=? AND pr_state!='MERGED'`, prState, id, prState); err != nil {
		return 0, err
	}
	if prState != "MERGED" {
		return 0, tx.Commit()
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO review_session_cleanups(review_id,worker_id)
 SELECT review_id, worker_id FROM (`+cleanupWorkers+`) WHERE review_id=?
 AND NOT EXISTS (SELECT 1 FROM review_reactions WHERE review_id=? AND status IN ('pending','running'))
 AND NOT EXISTS (SELECT 1 FROM review_runs WHERE review_id=? AND status='running')
 ON CONFLICT(review_id,worker_id) DO UPDATE SET done=0, leased=0, retry_at=0, pass=pass+1
 WHERE ? AND done=1`, id, id, id, retryCompleted)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n > 0 {
		_, err = tx.ExecContext(ctx, `UPDATE review_requests SET session_id='', updated_at=? WHERE id=? AND session_id!=''
 AND EXISTS(SELECT 1 FROM review_session_cleanups c WHERE c.review_id=review_requests.id
 AND c.worker_id=review_requests.worker_id)`, timeText(time.Now().UTC()), id)
		if err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// ClaimSessionCleanups leases one batch per worker. Unacknowledged rows become
// eligible again after a disconnect or server restart.
func (s *Store) ClaimSessionCleanups(ctx context.Context, workerID string, now time.Time, supportsRetry bool) ([]workerproto.ReviewCleanup, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer rollback(tx)
	rows, err := tx.QueryContext(ctx, `SELECT c.review_id,r.repo,c.pass FROM review_session_cleanups c
 JOIN review_requests r ON r.id=c.review_id WHERE c.worker_id=? AND c.done=0 AND (c.pass=0 OR ?) AND c.retry_at<=? AND r.status='archived' AND r.pr_state='MERGED'
 AND NOT EXISTS (SELECT 1 FROM review_session_cleanups busy WHERE busy.worker_id=c.worker_id AND busy.leased=1 AND busy.retry_at>?)
 ORDER BY c.retry_at,c.rowid LIMIT 16`, workerID, supportsRetry, now.Unix(), now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []workerproto.ReviewCleanup
	for rows.Next() {
		var item workerproto.ReviewCleanup
		if err := rows.Scan(&item.ReviewID, &item.Repo, &item.Pass); err != nil {
			return nil, err
		}
		batch = append(batch, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, item := range batch {
		_, err := tx.ExecContext(ctx, `UPDATE review_session_cleanups SET leased=1, retry_at=? WHERE review_id=? AND worker_id=?`, now.Add(10*time.Minute).Unix(), item.ReviewID, workerID)
		if err != nil {
			return nil, err
		}
	}
	return batch, tx.Commit()
}

func (s *Store) FinishSessionCleanup(ctx context.Context, workerID, reviewID string, pass int64, ok bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE review_session_cleanups SET done=?, leased=0 WHERE worker_id=? AND review_id=? AND pass=? AND leased=1`, ok, workerID, reviewID, pass)
	return err
}
