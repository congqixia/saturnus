package store

import (
	"database/sql"
	"errors"
	"time"
)

// reportItemsSchema / reportWatermarksSchema / reportRecipientsSchema are the
// canonical DDL; the migrate path reuses them when rebuilding old org-keyed
// tables with item-based identity.
const reportItemsSchema = `CREATE TABLE IF NOT EXISTS report_items (
	collector TEXT NOT NULL,
	item_id TEXT NOT NULL,
	ops_token_env TEXT NOT NULL DEFAULT '',
	ops_token TEXT NOT NULL DEFAULT '',
	ops_base TEXT NOT NULL DEFAULT '',
	added_by TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	PRIMARY KEY (collector, item_id)
)`

const reportWatermarksSchema = `CREATE TABLE IF NOT EXISTS report_watermarks (
	item_id TEXT NOT NULL,
	collector TEXT NOT NULL,
	last_after TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (item_id, collector)
)`

const reportRecipientsSchema = `CREATE TABLE IF NOT EXISTS report_recipients (
	item_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	recipient TEXT NOT NULL,
	added_by TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	PRIMARY KEY (item_id, kind, recipient)
)`

const reportSkipsSchema = `CREATE TABLE IF NOT EXISTS report_skips (
	collector TEXT NOT NULL,
	action TEXT NOT NULL,
	added_by TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	PRIMARY KEY (collector, action)
)`

// reportSchema defines the tables backing the periodic report module:
// command-configured collector items (with per-item Ops credentials),
// per (item, collector) watermarks, sent-event dedup keys, command-set
// notification recipients, and command-set per-collector action skip rules.
// An item is the unit a collector watches; for the changes collector an item
// is an org (its item_id is the org id).
var reportSchema = []string{
	reportItemsSchema,
	reportWatermarksSchema,
	`CREATE TABLE IF NOT EXISTS report_events_sent (
		dedup_key TEXT PRIMARY KEY,
		sent_at TEXT NOT NULL
	)`,
	reportRecipientsSchema,
	reportSkipsSchema,
}

// ReportItem is one command-configured collector item. The item's Ops token
// comes either from ops_token_env (an environment variable name reference) or
// ops_token (a literal value); ops_base is the Ops API base URL override.
type ReportItem struct {
	Collector   string    `json:"collector"`
	ItemID      string    `json:"item_id"`
	OpsTokenEnv string    `json:"ops_token_env,omitempty"` // env var name, never the token
	OpsToken    string    `json:"-"`                       // literal token; never serialized
	OpsBase     string    `json:"ops_base,omitempty"`
	AddedBy     string    `json:"added_by"`
	CreatedAt   time.Time `json:"created_at"`
}

// ItemWatermark is one persisted collection boundary.
type ItemWatermark struct {
	ItemID    string    `json:"item_id"`
	Collector string    `json:"collector"`
	LastAfter time.Time `json:"last_after"`
}

// ReportRecipient is one command-set notification target. ItemID is the item
// the recipient applies to; the empty item ID means the target is global
// (applies to every item without its own list).
type ReportRecipient struct {
	ItemID    string    `json:"item_id"`   // "" = global
	Kind      string    `json:"kind"`      // "dm" | "chat"
	Recipient string    `json:"recipient"` // open_id | chat_id
	AddedBy   string    `json:"added_by"`
	CreatedAt time.Time `json:"created_at"`
}

// ReportItems lists every command-configured item, newest first.
func (s *Store) ReportItems() ([]ReportItem, error) {
	rows, err := s.db.Query(`SELECT collector, item_id, ops_token_env, ops_token, ops_base, added_by, created_at FROM report_items ORDER BY collector, item_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReportItem
	for rows.Next() {
		var it ReportItem
		var raw string
		if err := rows.Scan(&it.Collector, &it.ItemID, &it.OpsTokenEnv, &it.OpsToken, &it.OpsBase, &it.AddedBy, &raw); err != nil {
			return nil, err
		}
		if it.CreatedAt, err = parseTime(raw); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ReportItemsForCollector lists the items configured for one collector,
// newest first.
func (s *Store) ReportItemsForCollector(collector string) ([]ReportItem, error) {
	rows, err := s.db.Query(`SELECT collector, item_id, ops_token_env, ops_token, ops_base, added_by, created_at FROM report_items WHERE collector=? ORDER BY item_id`, collector)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReportItem
	for rows.Next() {
		var it ReportItem
		var raw string
		if err := rows.Scan(&it.Collector, &it.ItemID, &it.OpsTokenEnv, &it.OpsToken, &it.OpsBase, &it.AddedBy, &raw); err != nil {
			return nil, err
		}
		if it.CreatedAt, err = parseTime(raw); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// AddReportItem inserts a collector item; it reports whether the item was
// newly added (false when it already existed).
func (s *Store) AddReportItem(collector, itemID, opsTokenEnv, opsToken, opsBase, addedBy string) (bool, error) {
	res, err := s.db.Exec(`INSERT INTO report_items(collector,item_id,ops_token_env,ops_token,ops_base,added_by,created_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(collector,item_id) DO NOTHING`, collector, itemID, opsTokenEnv, opsToken, opsBase, addedBy, timeText(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RemoveReportItem deletes a collector item; it reports whether one was
// actually removed.
func (s *Store) RemoveReportItem(collector, itemID string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM report_items WHERE collector=? AND item_id=?`, collector, itemID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReportWatermark returns the last-collected boundary for an item+collector,
// or the zero time when no watermark exists yet.
func (s *Store) ReportWatermark(itemID, collector string) (time.Time, error) {
	var raw string
	err := s.db.QueryRow(`SELECT last_after FROM report_watermarks WHERE item_id=? AND collector=?`, itemID, collector).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return parseTime(raw)
}

// SetReportWatermark upserts the collection boundary for an item+collector.
func (s *Store) SetReportWatermark(itemID, collector string, at time.Time) error {
	_, err := s.db.Exec(`INSERT INTO report_watermarks(item_id,collector,last_after,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(item_id,collector) DO UPDATE SET last_after=excluded.last_after, updated_at=excluded.updated_at`,
		itemID, collector, timeText(at), timeText(time.Now()))
	return err
}

// ReportWatermarks lists every persisted collection boundary.
func (s *Store) ReportWatermarks() ([]ItemWatermark, error) {
	rows, err := s.db.Query(`SELECT item_id, collector, last_after FROM report_watermarks ORDER BY item_id, collector`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ItemWatermark
	for rows.Next() {
		var raw string
		var w ItemWatermark
		if err := rows.Scan(&w.ItemID, &w.Collector, &raw); err != nil {
			return nil, err
		}
		if w.LastAfter, err = parseTime(raw); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// ReportEventSent reports whether a dedup key was already notified.
func (s *Store) ReportEventSent(key string) (bool, error) {
	var raw string
	err := s.db.QueryRow(`SELECT sent_at FROM report_events_sent WHERE dedup_key=?`, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// MarkReportEventsSent records dedup keys in a single transaction so a pass
// either persists all of its sent events or none.
func (s *Store) MarkReportEventsSent(keys []string, at time.Time) error {
	if len(keys) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT INTO report_events_sent(dedup_key,sent_at) VALUES(?,?)
		ON CONFLICT(dedup_key) DO NOTHING`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, key := range keys {
		if _, err := stmt.Exec(key, timeText(at)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReportRecipients lists every command-set recipient, global scope (empty item
// ID) and per-item, newest first.
func (s *Store) ReportRecipients() ([]ReportRecipient, error) {
	rows, err := s.db.Query(`SELECT item_id, kind, recipient, added_by, created_at FROM report_recipients ORDER BY item_id, kind, created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReportRecipient
	for rows.Next() {
		var r ReportRecipient
		var raw string
		if err := rows.Scan(&r.ItemID, &r.Kind, &r.Recipient, &r.AddedBy, &raw); err != nil {
			return nil, err
		}
		if r.CreatedAt, err = parseTime(raw); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddReportRecipient inserts a recipient for an item (empty item ID = global);
// it reports whether the recipient was newly added (false when it already
// existed).
func (s *Store) AddReportRecipient(itemID, kind, recipient, addedBy string) (bool, error) {
	res, err := s.db.Exec(`INSERT INTO report_recipients(item_id,kind,recipient,added_by,created_at) VALUES(?,?,?,?,?)
		ON CONFLICT(item_id,kind,recipient) DO NOTHING`, itemID, kind, recipient, addedBy, timeText(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RemoveReportRecipient deletes a recipient for an item (empty item ID =
// global); it reports whether one was actually removed.
func (s *Store) RemoveReportRecipient(itemID, kind, recipient string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM report_recipients WHERE item_id=? AND kind=? AND recipient=?`, itemID, kind, recipient)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReportSkip is one command-configured action-type skip rule for a collector:
// events whose action equals Action are dropped before render/send. The rule
// applies to every item of that collector (exact match).
type ReportSkip struct {
	Collector string    `json:"collector"`
	Action    string    `json:"action"`
	AddedBy   string    `json:"added_by"`
	CreatedAt time.Time `json:"created_at"`
}

// ReportSkips lists the skip rules for one collector, oldest first.
func (s *Store) ReportSkips(collector string) ([]ReportSkip, error) {
	rows, err := s.db.Query(`SELECT collector, action, added_by, created_at FROM report_skips WHERE collector=? ORDER BY action`, collector)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReportSkip
	for rows.Next() {
		var sk ReportSkip
		var raw string
		if err := rows.Scan(&sk.Collector, &sk.Action, &sk.AddedBy, &raw); err != nil {
			return nil, err
		}
		if sk.CreatedAt, err = parseTime(raw); err != nil {
			return nil, err
		}
		out = append(out, sk)
	}
	return out, rows.Err()
}

// ReportSkipsAll lists every skip rule across collectors, grouped by
// collector.
func (s *Store) ReportSkipsAll() ([]ReportSkip, error) {
	rows, err := s.db.Query(`SELECT collector, action, added_by, created_at FROM report_skips ORDER BY collector, action`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReportSkip
	for rows.Next() {
		var sk ReportSkip
		var raw string
		if err := rows.Scan(&sk.Collector, &sk.Action, &sk.AddedBy, &raw); err != nil {
			return nil, err
		}
		if sk.CreatedAt, err = parseTime(raw); err != nil {
			return nil, err
		}
		out = append(out, sk)
	}
	return out, rows.Err()
}

// AddReportSkip inserts a skip rule for a collector; it reports whether the
// rule was newly added (false when it already existed).
func (s *Store) AddReportSkip(collector, action, addedBy string) (bool, error) {
	res, err := s.db.Exec(`INSERT INTO report_skips(collector,action,added_by,created_at) VALUES(?,?,?,?)
		ON CONFLICT(collector,action) DO NOTHING`, collector, action, addedBy, timeText(time.Now()))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RemoveReportSkip deletes a skip rule; it reports whether one was actually
// removed.
func (s *Store) RemoveReportSkip(collector, action string) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM report_skips WHERE collector=? AND action=?`, collector, action)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
