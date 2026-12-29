package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// GithubUserLink binds one GitHub login to the Feishu user who owns it. The
// review module consults this mapping when attributing a review's requester:
// a PR authored by the bound GitHub user is attributed to the Feishu user,
// instead of whoever pasted the PR link into chat.
type GithubUserLink struct {
	// GithubID is the GitHub login (normalized to lower case).
	GithubID string `json:"github_id"`
	// LarkOpenID is the Feishu open_id of the owning user.
	LarkOpenID string `json:"lark_open_id"`
	// LarkName is the Feishu display name, resolved at bind time when possible.
	LarkName string `json:"lark_name"`
	// BoundBy is the open_id of the admin who created the mapping (for audit).
	BoundBy   string    `json:"bound_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ReviewFollower records a Feishu user who is interested in a review but is
// not its requester. When the requester is resolved from the GitHub↔Feishu
// mapping (the PR author), every other source (the message sender and any
// explicitly attributed user) is stored as a task follower, never as the
// review requester.
type ReviewFollower struct {
	ReviewID  string    `json:"review_id"`
	OpenID    string    `json:"open_id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// BindGithubUserLink creates or replaces the mapping for one GitHub login.
func (s *Store) BindGithubUserLink(link GithubUserLink) (GithubUserLink, error) {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return GithubUserLink{}, err
	}
	defer rollback(tx)

	now := time.Now().UTC()
	if link.CreatedAt.IsZero() {
		link.CreatedAt = now
	}
	link.UpdatedAt = now
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO github_user_links (github_id, lark_open_id, lark_name, bound_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(github_id) DO UPDATE SET
			lark_open_id = excluded.lark_open_id,
			lark_name = excluded.lark_name,
			bound_by = excluded.bound_by,
			updated_at = excluded.updated_at
	`, link.GithubID, link.LarkOpenID, link.LarkName, link.BoundBy, timeText(link.CreatedAt), timeText(link.UpdatedAt)); err != nil {
		return GithubUserLink{}, err
	}
	if err := audit(ctx, tx, "user:"+link.BoundBy, "github_link.bind", link.GithubID, mustJSON(link)); err != nil {
		return GithubUserLink{}, err
	}
	return link, tx.Commit()
}

// GetGithubUserLink returns the mapping for a GitHub login, or ErrNotFound.
func (s *Store) GetGithubUserLink(githubID string) (GithubUserLink, error) {
	row := s.db.QueryRow(`
		SELECT github_id, lark_open_id, lark_name, bound_by, created_at, updated_at
		FROM github_user_links
		WHERE github_id = ?
	`, githubID)
	link, err := scanGithubUserLink(row)
	if errors.Is(err, sql.ErrNoRows) {
		return GithubUserLink{}, ErrNotFound
	}
	return link, err
}

// ListGithubUserLinks returns every GitHub↔Feishu mapping, newest first.
func (s *Store) ListGithubUserLinks() []GithubUserLink {
	rows, err := s.db.Query(`
		SELECT github_id, lark_open_id, lark_name, bound_by, created_at, updated_at
		FROM github_user_links
		ORDER BY created_at DESC
	`)
	if err != nil {
		return []GithubUserLink{}
	}
	defer rows.Close()

	out := []GithubUserLink{}
	for rows.Next() {
		link, err := scanGithubUserLink(rows)
		if err == nil {
			out = append(out, link)
		}
	}
	return out
}

// GithubUserLinkCount reports how many mappings exist. The review module uses
// it to skip the PR-author lookup entirely when no mapping can match.
func (s *Store) GithubUserLinkCount() int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM github_user_links`).Scan(&n)
	return n
}

// DeleteGithubUserLink removes the mapping for a GitHub login.
func (s *Store) DeleteGithubUserLink(githubID string) error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx)

	result, err := tx.ExecContext(ctx, `DELETE FROM github_user_links WHERE github_id = ?`, githubID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	if err := audit(ctx, tx, "system", "github_link.unbind", githubID, mustJSON(map[string]any{"github_id": githubID})); err != nil {
		return err
	}
	return tx.Commit()
}

// SetReviewFollowers replaces the follower set of a review (fresh submission).
func (s *Store) SetReviewFollowers(reviewID string, followers []ReviewFollower) error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx)
	if err := replaceReviewFollowersTx(ctx, tx, reviewID, followers); err != nil {
		return err
	}
	return tx.Commit()
}

// AddReviewFollowers merges new followers into a review's existing set without
// disturbing the ones already recorded (re-run / retry path).
func (s *Store) AddReviewFollowers(reviewID string, followers []ReviewFollower) error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer rollback(tx)
	if err := insertReviewFollowersTx(ctx, tx, reviewID, followers); err != nil {
		return err
	}
	return tx.Commit()
}

func replaceReviewFollowersTx(ctx context.Context, tx *sql.Tx, reviewID string, followers []ReviewFollower) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM review_followers WHERE review_id = ?`, reviewID); err != nil {
		return err
	}
	return insertReviewFollowersTx(ctx, tx, reviewID, followers)
}

func insertReviewFollowersTx(ctx context.Context, tx *sql.Tx, reviewID string, followers []ReviewFollower) error {
	now := time.Now().UTC()
	for _, f := range followers {
		if f.OpenID == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO review_followers (review_id, open_id, name, created_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(review_id, open_id) DO NOTHING
		`, reviewID, f.OpenID, f.Name, timeText(now)); err != nil {
			return err
		}
	}
	return nil
}

// ListReviewFollowers returns a review's task followers in insertion order.
func (s *Store) ListReviewFollowers(reviewID string) []ReviewFollower {
	rows, err := s.db.Query(`
		SELECT review_id, open_id, name, created_at
		FROM review_followers
		WHERE review_id = ?
		ORDER BY created_at, open_id
	`, reviewID)
	if err != nil {
		return []ReviewFollower{}
	}
	defer rows.Close()

	out := []ReviewFollower{}
	for rows.Next() {
		var f ReviewFollower
		var createdAt string
		if err := rows.Scan(&f.ReviewID, &f.OpenID, &f.Name, &createdAt); err != nil {
			continue
		}
		f.CreatedAt, _ = parseTime(createdAt)
		out = append(out, f)
	}
	return out
}

type githubUserLinkScanner interface {
	Scan(dest ...any) error
}

func scanGithubUserLink(row githubUserLinkScanner) (GithubUserLink, error) {
	var link GithubUserLink
	var createdAt string
	var updatedAt string
	if err := row.Scan(&link.GithubID, &link.LarkOpenID, &link.LarkName, &link.BoundBy, &createdAt, &updatedAt); err != nil {
		return GithubUserLink{}, err
	}
	link.CreatedAt, _ = parseTime(createdAt)
	link.UpdatedAt, _ = parseTime(updatedAt)
	return link, nil
}
