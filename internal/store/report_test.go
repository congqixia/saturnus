package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestReportWatermarkAndEventDedup(t *testing.T) {
	st, err := Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// No watermark yet -> zero time.
	got, err := st.ReportWatermark("org-a", "changes")
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsZero() {
		t.Fatalf("expected zero watermark, got %v", got)
	}

	// Set and read back.
	first := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	if err := st.SetReportWatermark("org-a", "changes", first); err != nil {
		t.Fatal(err)
	}
	got, err = st.ReportWatermark("org-a", "changes")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(first) {
		t.Fatalf("watermark = %v, want %v", got, first)
	}

	// Upsert advances it.
	second := first.Add(30 * time.Minute)
	if err := st.SetReportWatermark("org-a", "changes", second); err != nil {
		t.Fatal(err)
	}
	got, _ = st.ReportWatermark("org-a", "changes")
	if !got.Equal(second) {
		t.Fatalf("watermark = %v, want %v", got, second)
	}

	// Watermarks list is per (org, collector).
	if err := st.SetReportWatermark("org-b", "changes", first); err != nil {
		t.Fatal(err)
	}
	ws, err := st.ReportWatermarks()
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 2 {
		t.Fatalf("expected 2 watermarks, got %d", len(ws))
	}
	if ws[0].ItemID != "org-a" || ws[0].Collector != "changes" {
		t.Fatalf("unexpected first watermark: %#v", ws[0])
	}

	// Dedup keys start unsent, then are marked and reported.
	if sent, err := st.ReportEventSent("k1"); err != nil || sent {
		t.Fatalf("expected k1 unsent (err=%v)", err)
	}
	if err := st.MarkReportEventsSent([]string{"k1", "k2"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"k1", "k2"} {
		if sent, err := st.ReportEventSent(key); err != nil || !sent {
			t.Fatalf("expected %s sent (err=%v)", key, err)
		}
	}
	// Re-marking existing keys is idempotent.
	if err := st.MarkReportEventsSent([]string{"k1"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if sent, _ := st.ReportEventSent("k1"); !sent {
		t.Fatal("k1 should still be sent")
	}
}

func TestReportItems(t *testing.T) {
	st, err := Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	items, err := st.ReportItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("expected no items, got %#v", items)
	}

	// Add is idempotent; second add reports not-added.
	added, err := st.AddReportItem("changes", "org-a", "OPS_KEY_A", "", "", "ou_admin")
	if err != nil || !added {
		t.Fatalf("add item: added=%v err=%v", added, err)
	}
	if added, err := st.AddReportItem("changes", "org-a", "OPS_KEY_A", "", "", "ou_admin"); err != nil || added {
		t.Fatalf("re-add item: expected already present (added=%v err=%v)", added, err)
	}
	// A literal token item and a second collector share no namespace.
	if added, err := st.AddReportItem("changes", "org-b", "", "tok-literal", "https://ops.b", "ou_admin"); err != nil || !added {
		t.Fatalf("add org-b item: added=%v err=%v", added, err)
	}
	if added, err := st.AddReportItem("other-collector", "region-x", "", "", "", "ou_admin"); err != nil || !added {
		t.Fatalf("add other-collector item: added=%v err=%v", added, err)
	}

	all, err := st.ReportItems()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 items, got %#v", all)
	}
	var a, b, r *ReportItem
	for i := range all {
		switch {
		case all[i].ItemID == "org-a":
			a = &all[i]
		case all[i].ItemID == "org-b":
			b = &all[i]
		case all[i].ItemID == "region-x":
			r = &all[i]
		}
	}
	if a == nil || a.OpsTokenEnv != "OPS_KEY_A" || a.AddedBy != "ou_admin" || a.CreatedAt.IsZero() {
		t.Fatalf("unexpected org-a item: %#v", a)
	}
	if b == nil || b.OpsToken != "tok-literal" || b.OpsBase != "https://ops.b" {
		t.Fatalf("unexpected org-b item: %#v", b)
	}
	if r == nil || r.Collector != "other-collector" {
		t.Fatalf("unexpected region item: %#v", r)
	}

	// Per-collector listing only returns that collector's items.
	changes, err := st.ReportItemsForCollector("changes")
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 2 {
		t.Fatalf("expected 2 changes items, got %#v", changes)
	}

	// Remove: missing reports not-removed; then removes cleanly per
	// (collector, item).
	if removed, err := st.RemoveReportItem("changes", "org-missing"); err != nil || removed {
		t.Fatalf("remove missing: removed=%v err=%v", removed, err)
	}
	if removed, err := st.RemoveReportItem("changes", "org-a"); err != nil || !removed {
		t.Fatalf("remove org-a: removed=%v err=%v", removed, err)
	}
	if removed, err := st.RemoveReportItem("other-collector", "region-x"); err != nil || !removed {
		t.Fatalf("remove region-x: removed=%v err=%v", removed, err)
	}
	all, _ = st.ReportItems()
	if len(all) != 1 {
		t.Fatalf("expected 1 item after removal, got %#v", all)
	}
}

func TestReportSkips(t *testing.T) {
	st, err := Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	skips, err := st.ReportSkips("changes")
	if err != nil {
		t.Fatal(err)
	}
	if len(skips) != 0 {
		t.Fatalf("expected no skips, got %#v", skips)
	}

	// Add is idempotent.
	added, err := st.AddReportSkip("changes", "STOP", "ou_admin")
	if err != nil || !added {
		t.Fatalf("add skip: added=%v err=%v", added, err)
	}
	if added, err := st.AddReportSkip("changes", "STOP", "ou_admin"); err != nil || added {
		t.Fatalf("re-add skip: expected already present (added=%v err=%v)", added, err)
	}
	if added, err := st.AddReportSkip("changes", "CREATE", "ou_admin"); err != nil || !added {
		t.Fatalf("add second skip: added=%v err=%v", added, err)
	}
	// Different collectors share no namespace.
	if added, err := st.AddReportSkip("other-collector", "STOP", "ou_admin"); err != nil || !added {
		t.Fatalf("add other-collector skip: added=%v err=%v", added, err)
	}

	got, err := st.ReportSkips("changes")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 changes skips, got %#v", got)
	}
	if got[0].Action != "CREATE" || got[0].AddedBy != "ou_admin" || got[0].CreatedAt.IsZero() {
		t.Fatalf("unexpected skip row: %#v", got[0])
	}
	if got[1].Action != "STOP" {
		t.Fatalf("unexpected skip row: %#v", got[1])
	}

	all, err := st.ReportSkipsAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("expected 3 skips across collectors, got %#v", all)
	}

	// Remove: missing reports not-removed; then removes cleanly per
	// (collector, action).
	if removed, err := st.RemoveReportSkip("changes", "PAUSE"); err != nil || removed {
		t.Fatalf("remove missing: removed=%v err=%v", removed, err)
	}
	if removed, err := st.RemoveReportSkip("changes", "STOP"); err != nil || !removed {
		t.Fatalf("remove STOP: removed=%v err=%v", removed, err)
	}
	// The other-collector STOP survives.
	all, _ = st.ReportSkipsAll()
	if len(all) != 2 {
		t.Fatalf("expected 2 skips after removal, got %#v", all)
	}
}

func TestReportOrgToItemMigration(t *testing.T) {
	// Simulate a database created before the item abstraction: report_watermarks
	// and report_recipients keyed on an org column. Open() must migrate them to
	// item_id and preserve the data.
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE report_watermarks (
		org TEXT NOT NULL, collector TEXT NOT NULL, last_after TEXT NOT NULL,
		updated_at TEXT NOT NULL, PRIMARY KEY (org, collector)
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE report_recipients (
		org TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL, recipient TEXT NOT NULL,
		added_by TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL,
		PRIMARY KEY (org, kind, recipient)
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO report_watermarks(org,collector,last_after,updated_at)
		VALUES('org-a','changes','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO report_recipients(org,kind,recipient,added_by,created_at)
		VALUES('org-a','dm','ou_old','ou_admin','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO report_recipients(org,kind,recipient,added_by,created_at)
		VALUES('','dm','ou_global','ou_admin','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// The org-keyed watermark is now an item watermark under the same value.
	wm, err := st.ReportWatermark("org-a", "changes")
	if err != nil {
		t.Fatal(err)
	}
	if wm.IsZero() {
		t.Fatal("watermark lost during org->item migration")
	}

	// Recipients keep their scope (org-a item + global).
	recs, err := st.ReportRecipients()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 recipients after migration, got %#v", recs)
	}
	scopes := map[string]bool{}
	for _, r := range recs {
		scopes[r.ItemID+"|"+r.Recipient] = true
	}
	if !scopes["org-a|ou_old"] || !scopes["|ou_global"] {
		t.Fatalf("recipient scopes lost in migration: %#v", recs)
	}

	// New tables are usable alongside the migrated ones.
	if _, err := st.AddReportItem("changes", "org-b", "", "", "", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetReportWatermark("org-b", "changes", time.Now()); err != nil {
		t.Fatal(err)
	}
	// The old column really is gone (rebuild, not in-place rename).
	if has, err := st.tableHasColumn(context.Background(), "report_watermarks", "org"); err != nil || has {
		t.Fatalf("org column should be removed after migration (has=%v err=%v)", has, err)
	}
}

func TestReportRecipients(t *testing.T) {
	st, err := Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Empty list initially.
	recs, err := st.ReportRecipients()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("expected no recipients, got %#v", recs)
	}

	// Add is idempotent; second add reports not-added.
	added, err := st.AddReportRecipient("", "dm", "ou_a", "ou_admin")
	if err != nil || !added {
		t.Fatalf("add global dm: added=%v err=%v", added, err)
	}
	if added, err := st.AddReportRecipient("", "dm", "ou_a", "ou_admin"); err != nil || added {
		t.Fatalf("re-add dm: expected already present (added=%v err=%v)", added, err)
	}
	if added, err := st.AddReportRecipient("", "chat", "oc_group", "ou_admin"); err != nil || !added {
		t.Fatalf("add global chat: added=%v err=%v", added, err)
	}
	// The same recipient can exist under different item scopes.
	if added, err := st.AddReportRecipient("org-x", "dm", "ou_a", "ou_admin"); err != nil || !added {
		t.Fatalf("add org-x dm: added=%v err=%v", added, err)
	}

	recs, err = st.ReportRecipients()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("expected 3 recipients, got %#v", recs)
	}
	var globalDM, globalChat, itemXDM *ReportRecipient
	for i := range recs {
		switch {
		case recs[i].ItemID == "" && recs[i].Kind == "dm":
			globalDM = &recs[i]
		case recs[i].ItemID == "" && recs[i].Kind == "chat":
			globalChat = &recs[i]
		case recs[i].ItemID == "org-x":
			itemXDM = &recs[i]
		}
	}
	if globalDM == nil || globalDM.Recipient != "ou_a" || globalDM.AddedBy != "ou_admin" || globalDM.CreatedAt.IsZero() {
		t.Fatalf("unexpected global dm recipient: %#v", globalDM)
	}
	if globalChat == nil || globalChat.Recipient != "oc_group" {
		t.Fatalf("unexpected global chat recipient: %#v", globalChat)
	}
	if itemXDM == nil || itemXDM.Recipient != "ou_a" || itemXDM.ItemID != "org-x" {
		t.Fatalf("unexpected org-x recipient: %#v", itemXDM)
	}

	// Remove: missing target reports not-removed; then removes cleanly, and
	// removing one item scope does not touch the global row.
	if removed, err := st.RemoveReportRecipient("", "dm", "ou_missing"); err != nil || removed {
		t.Fatalf("remove missing: removed=%v err=%v", removed, err)
	}
	if removed, err := st.RemoveReportRecipient("org-x", "dm", "ou_a"); err != nil || !removed {
		t.Fatalf("remove org-x dm: removed=%v err=%v", removed, err)
	}
	// Global dm row still present.
	if recs, _ := st.ReportRecipients(); len(recs) != 2 {
		t.Fatalf("expected 2 recipients after org-x removal, got %#v", recs)
	}
	if removed, err := st.RemoveReportRecipient("", "dm", "ou_a"); err != nil || !removed {
		t.Fatalf("remove global dm: removed=%v err=%v", removed, err)
	}
	if removed, err := st.RemoveReportRecipient("", "chat", "oc_group"); err != nil || !removed {
		t.Fatalf("remove chat: removed=%v err=%v", removed, err)
	}
	recs, _ = st.ReportRecipients()
	if len(recs) != 0 {
		t.Fatalf("expected empty recipients after removal, got %#v", recs)
	}
}
