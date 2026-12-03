package report

import (
	"context"
	"strings"
	"testing"
	"time"

	"saturnus/internal/store"
)

func testConfig() *Config {
	return &Config{
		Enabled:            true,
		ChironBin:          "chiron",
		Interval:           15 * time.Minute,
		Timeout:            time.Minute,
		Collectors:         []string{"changes"},
		GlobalOpsToken:     "tok-test",
		CommandAllowedUser: []string{"ou_admin"},
	}
}

// addItem registers a changes item (no per-item credentials; the config's
// GlobalOpsToken resolves them).
func addItem(t *testing.T, st *store.Store, itemID string) {
	t.Helper()
	if _, err := st.AddReportItem("changes", itemID, "", "", "", "ou_admin"); err != nil {
		t.Fatal(err)
	}
}

func TestRunOnceFirstRunRecordsWatermarkOnly(t *testing.T) {
	svc, st, fc := newTestService(t, testConfig(), &fakeSender{enabled: true})
	addItem(t, st, "org-a")
	now := time.Now().UTC()

	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// No collection happened: the first run only records the watermark.
	if fc.since != (time.Time{}) {
		t.Fatalf("collector should not run on a backfill-off first pass, since=%v", fc.since)
	}
	if res.Sent != 0 || res.Collected != 0 {
		t.Fatalf("unexpected result: %#v", res)
	}
	wm, err := st.ReportWatermark("org-a", "changes")
	if err != nil {
		t.Fatal(err)
	}
	want := now.Add(-svc.cfg.Interval)
	if diff := wm.Sub(want); diff < -time.Minute || diff > time.Minute {
		t.Fatalf("watermark = %v, want ~%v", wm, want)
	}
}

func TestRunOnceBackfillSendsAndAdvances(t *testing.T) {
	cfg := testConfig()
	cfg.BackfillOnStart = true
	sender := &fakeSender{enabled: true}
	svc, st, fc := newTestService(t, cfg, sender)
	addItem(t, st, "org-a")
	fc.events = []Event{testEvent("org-a", "in-1", "CREATE", time.Now())}

	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Collected != 1 || res.Sent != 1 || res.Recipients != 1 || res.Items != 1 {
		t.Fatalf("unexpected result: %#v", res)
	}
	if len(sender.sent) != 1 || sender.sent[0] != "open_id:ou_admin" {
		t.Fatalf("sent = %#v, want one DM to ou_admin", sender.sent)
	}
	// Dedup key recorded, watermark advanced to now.
	if sent, err := st.ReportEventSent(fc.events[0].DedupKey()); err != nil || !sent {
		t.Fatalf("dedup not recorded (err=%v)", err)
	}
	wm, _ := st.ReportWatermark("org-a", "changes")
	if diff := time.Now().UTC().Sub(wm); diff < -time.Minute || diff > time.Minute {
		t.Fatalf("watermark = %v, want ~now", wm)
	}

	// A second pass with the same events sends nothing (deduped).
	fc.events = []Event{testEvent("org-a", "in-1", "CREATE", time.Now())}
	res, err = svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Collected != 0 || res.Sent != 0 || len(sender.sent) != 1 {
		t.Fatalf("second pass should dedup everything: %#v sent=%#v", res, sender.sent)
	}
}

func TestRunOnceSendFailureRetriesWindow(t *testing.T) {
	cfg := testConfig()
	cfg.BackfillOnStart = true
	sender := &fakeSender{enabled: true, err: errSendFailed}
	svc, st, fc := newTestService(t, cfg, sender)
	addItem(t, st, "org-a")
	fc.events = []Event{testEvent("org-a", "in-1", "CREATE", time.Now())}

	if _, err := svc.RunOnce(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	// All sends failed: watermark stays zero, dedup not recorded.
	if wm, _ := st.ReportWatermark("org-a", "changes"); !wm.IsZero() {
		t.Fatalf("watermark advanced despite send failure: %v", wm)
	}
	if sent, _ := st.ReportEventSent(fc.events[0].DedupKey()); sent {
		t.Fatal("dedup recorded despite send failure")
	}

	// Fix the sender; the same window is retried and eventually delivered.
	sender.err = nil
	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 1 {
		t.Fatalf("retry should deliver once: %#v", res)
	}
	// One failed attempt + one successful retry.
	if len(sender.sent) != 2 || sender.sent[1] != "open_id:ou_admin" {
		t.Fatalf("sent = %#v, want failed attempt then successful retry", sender.sent)
	}
	if wm, _ := st.ReportWatermark("org-a", "changes"); wm.IsZero() {
		t.Fatal("watermark not advanced after successful retry")
	}
}

func TestRunOnceNoDeliverableRecipientsAdvances(t *testing.T) {
	cfg := testConfig()
	cfg.BackfillOnStart = true
	cfg.CommandAllowedUser = nil // no DM default
	sender := &fakeSender{enabled: true}
	svc, st, fc := newTestService(t, cfg, sender)
	addItem(t, st, "org-a")
	fc.events = []Event{testEvent("org-a", "in-1", "CREATE", time.Now())}

	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 0 {
		t.Fatalf("should not send with no recipients: %#v", sender.sent)
	}
	// Design: with no deliverable recipients the pass still advances.
	if res.Sent != 1 {
		t.Fatalf("expected events treated as handled, got %#v", res)
	}
	if wm, _ := st.ReportWatermark("org-a", "changes"); wm.IsZero() {
		t.Fatal("watermark should advance with no deliverable recipients")
	}
}

func TestRunOnceCollectErrorKeepsWatermark(t *testing.T) {
	svc, st, fc := newTestService(t, testConfig(), &fakeSender{enabled: true})
	addItem(t, st, "org-a")
	// Establish a watermark first.
	first := time.Now().UTC().Add(-time.Hour)
	if err := st.SetReportWatermark("org-a", "changes", first); err != nil {
		t.Fatal(err)
	}
	fc.err = errCollectFailed

	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Collected != 0 || res.Sent != 0 {
		t.Fatalf("collect error should yield empty result: %#v", res)
	}
	if wm, _ := st.ReportWatermark("org-a", "changes"); !wm.Equal(first) {
		t.Fatalf("watermark moved on collect error: %v", wm)
	}
}

func TestRunOnceSkipsItemWithoutToken(t *testing.T) {
	cfg := testConfig()
	cfg.GlobalOpsToken = "" // nothing resolves
	cfg.BackfillOnStart = true
	svc, st, fc := newTestService(t, cfg, &fakeSender{enabled: true})
	addItem(t, st, "org-a")

	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Items != 0 || res.Collected != 0 {
		t.Fatalf("tokenless item should be skipped: %#v", res)
	}
	if fc.since != (time.Time{}) {
		t.Fatal("collector must not run for a tokenless item")
	}
	if wm, _ := st.ReportWatermark("org-a", "changes"); !wm.IsZero() {
		t.Fatal("no watermark should be recorded for a skipped item")
	}
}

func TestRunOnceItemsFilter(t *testing.T) {
	cfg := testConfig()
	cfg.BackfillOnStart = true
	sender := &fakeSender{enabled: true}
	svc, st, fc := newTestService(t, cfg, sender)
	addItem(t, st, "org-a")
	addItem(t, st, "org-b")
	fc.events = []Event{testEvent("org-a", "in-1", "CREATE", time.Now())}

	res, err := svc.RunOnce(context.Background(), []string{"org-b"})
	if err != nil {
		t.Fatal(err)
	}
	// Only org-b ran (its watermark exists); org-a untouched.
	if wm, _ := st.ReportWatermark("org-b", "changes"); wm.IsZero() {
		t.Fatal("org-b watermark should be set")
	}
	if wm, _ := st.ReportWatermark("org-a", "changes"); !wm.IsZero() {
		t.Fatal("org-a should not have run")
	}
	if res.Items != 1 {
		t.Fatalf("expected 1 item run, got %#v", res)
	}
}

func TestRunOnceSendsPerItemRecipients(t *testing.T) {
	cfg := testConfig()
	cfg.BackfillOnStart = true
	sender := &fakeSender{enabled: true}
	svc, st, _ := newTestService(t, cfg, sender)
	addItem(t, st, "org-a")
	addItem(t, st, "org-b")
	if _, err := st.AddReportRecipient("org-a", "dm", "ou_orga", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReportRecipient("org-b", "dm", "ou_orgb", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	// Each item produces its own event; the fake collector must know the item
	// it is collecting for.
	svc.collectorFactory = func(name string, item Item, bin string) (Collector, error) {
		fc := &fakeCollector{name: name}
		at := time.Now()
		if item.ID == "org-a" {
			fc.events = []Event{testEvent("org-a", "in-1", "CREATE", at)}
		} else {
			fc.events = []Event{testEvent("org-b", "in-2", "STOP", at)}
		}
		return fc, nil
	}

	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Sent != 2 || res.Recipients != 2 || res.Items != 2 {
		t.Fatalf("unexpected result: %#v", res)
	}
	// Each item's report went only to its own recipients; the default
	// (ou_admin) is never used while both items have their own lists.
	want := []string{"open_id:ou_orga", "open_id:ou_orgb"}
	if len(sender.sent) != 2 || sender.sent[0] != want[0] || sender.sent[1] != want[1] {
		t.Fatalf("sent = %#v, want %#v", sender.sent, want)
	}
}

func TestRunOnceSkipsConfiguredActions(t *testing.T) {
	cfg := testConfig()
	cfg.BackfillOnStart = true
	sender := &fakeSender{enabled: true}
	svc, st, fc := newTestService(t, cfg, sender)
	addItem(t, st, "org-a")
	if _, err := st.AddReportSkip("changes", "STOP", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	fc.events = []Event{
		testEvent("org-a", "in-1", "CREATE", at),
		testEvent("org-a", "in-2", "STOP", at.Add(time.Minute)),
	}

	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Collected != 1 || res.Sent != 1 || res.Items != 1 {
		t.Fatalf("unexpected result: %#v", res)
	}
	// Only the CREATE report went out; the skipped STOP event is neither
	// sent nor deduped.
	if len(sender.sent) != 1 || sender.sent[0] != "open_id:ou_admin" {
		t.Fatalf("sent = %#v, want only the CREATE report to ou_admin", sender.sent)
	}
	if sent, _ := st.ReportEventSent(testEvent("org-a", "in-2", "STOP", at.Add(time.Minute)).DedupKey()); sent {
		t.Fatal("skipped STOP event must not be deduped")
	}
	// The watermark still advances so the window is not re-read.
	if wm, _ := st.ReportWatermark("org-a", "changes"); wm.IsZero() {
		t.Fatal("watermark should advance despite skipped events")
	}
}

func TestPreviewItemAppliesSkips(t *testing.T) {
	svc, st, fc := newTestService(t, testConfig(), nil)
	addItem(t, st, "org-a")
	if _, err := st.AddReportSkip("changes", "STOP", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	fc.events = []Event{
		testEvent("org-a", "in-1", "STOP", at),
		testEvent("org-a", "in-2", "CREATE", at),
	}
	events, text, err := svc.PreviewItem(context.Background(), "changes", "org-a", at.Add(-time.Hour), at)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Action != "CREATE" {
		t.Fatalf("events = %#v, want only CREATE", events)
	}
	if !strings.Contains(text, "CREATE") || strings.Contains(text, "STOP") {
		t.Fatalf("rendered text wrong: %q", text)
	}
}

func TestDisabledServiceDoesNothing(t *testing.T) {
	cfg := testConfig()
	cfg.Enabled = false
	svc, st, fc := newTestService(t, cfg, &fakeSender{enabled: true})
	addItem(t, st, "org-a")
	fc.events = []Event{testEvent("org-a", "in-1", "CREATE", time.Now())}
	res, err := svc.RunOnce(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res != (PassResult{}) {
		t.Fatalf("disabled module should return zero result, got %#v", res)
	}
	if fc.since != (time.Time{}) {
		t.Fatal("disabled module should not collect")
	}
}

func TestStatus(t *testing.T) {
	cfg := testConfig()
	cfg.BackfillOnStart = true
	svc, st, fc := newTestService(t, cfg, &fakeSender{enabled: true})
	addItem(t, st, "org-a")
	fc.events = []Event{testEvent("org-a", "in-1", "CREATE", time.Now())}
	if _, err := svc.RunOnce(context.Background(), nil); err != nil {
		t.Fatal(err)
	}

	stOut := svc.Status()
	if !stOut.Enabled || stOut.Interval != "15m0s" {
		t.Fatalf("unexpected status: %#v", stOut)
	}
	if len(stOut.Items) != 1 || stOut.Items[0].ItemID != "org-a" || !stOut.Items[0].TokenOK || stOut.Items[0].HasOpsToken {
		t.Fatalf("items = %#v", stOut.Items)
	}
	// No command-set recipients stored; the resolved view shows the default.
	if len(stOut.Recipients) != 0 {
		t.Fatalf("stored recipients = %#v, want none", stOut.Recipients)
	}
	if len(stOut.Resolved) != 1 || stOut.Resolved[0].ItemID != "org-a" ||
		len(stOut.Resolved[0].Recipients) != 1 ||
		stOut.Resolved[0].Recipients[0].ID != "ou_admin" ||
		stOut.Resolved[0].Recipients[0].Source != SourceDefault {
		t.Fatalf("resolved = %#v", stOut.Resolved)
	}
	if len(stOut.Watermarks) != 1 || stOut.Watermarks[0].ItemID != "org-a" {
		t.Fatalf("watermarks = %#v", stOut.Watermarks)
	}
}

func TestStatusRedactsLiteralToken(t *testing.T) {
	cfg := testConfig()
	svc, st, _ := newTestService(t, cfg, nil)
	if _, err := st.AddReportItem("changes", "org-secret", "", "tok-literal", "", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	items := svc.ItemViews()
	if len(items) != 1 || !items[0].HasOpsToken || items[0].OpsTokenEnv != "" {
		t.Fatalf("items = %#v", items)
	}
	// The literal token must never appear in the sanitized view.
	for _, it := range items {
		if it.OpsTokenEnv == "tok-literal" || it.OpsBase == "tok-literal" {
			t.Fatalf("token leaked into view: %#v", it)
		}
	}
}

func TestPreviewItem(t *testing.T) {
	cfg := testConfig()
	sender := &fakeSender{enabled: true}
	svc, st, fc := newTestService(t, cfg, sender)
	addItem(t, st, "org-a")
	at := time.Now()
	fc.events = []Event{testEvent("org-a", "in-1", "CREATE", at)}

	events, text, err := svc.PreviewItem(context.Background(), "changes", "org-a", at.Add(-time.Hour), at)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %#v", events)
	}
	if !strings.Contains(text, "in-1") || !strings.Contains(text, "CREATE") {
		t.Fatalf("rendered text missing event: %q", text)
	}
	// Read-only: nothing sent, no watermark recorded, no dedup.
	if len(sender.sent) != 0 {
		t.Fatalf("preview must not send: %#v", sender.sent)
	}
	if wm, _ := st.ReportWatermark("org-a", "changes"); !wm.IsZero() {
		t.Fatalf("preview must not advance the watermark: %v", wm)
	}
	if sent, _ := st.ReportEventSent(events[0].DedupKey()); sent {
		t.Fatal("preview must not record dedup keys")
	}
}

func TestPreviewItemEmptyWindow(t *testing.T) {
	svc, st, fc := newTestService(t, testConfig(), &fakeSender{enabled: true})
	addItem(t, st, "org-a")
	fc.events = nil
	at := time.Now()
	events, text, err := svc.PreviewItem(context.Background(), "changes", "org-a", at.Add(-time.Hour), at)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 || text != "" {
		t.Fatalf("expected empty preview, got events=%#v text=%q", events, text)
	}
}

func TestPreviewItemNoToken(t *testing.T) {
	cfg := testConfig()
	cfg.GlobalOpsToken = "" // nothing resolves
	svc, st, _ := newTestService(t, cfg, nil)
	addItem(t, st, "org-a")
	if _, _, err := svc.PreviewItem(context.Background(), "changes", "org-a", time.Now().Add(-time.Hour), time.Now()); err == nil || !strings.Contains(err.Error(), "no Ops token") {
		t.Fatalf("expected no-token error, got %v", err)
	}
}

func TestPreviewItemUnknownItem(t *testing.T) {
	svc, st, _ := newTestService(t, testConfig(), nil)
	addItem(t, st, "org-a")
	if _, _, err := svc.PreviewItem(context.Background(), "changes", "org-unknown", time.Now().Add(-time.Hour), time.Now()); err == nil || !strings.Contains(err.Error(), "no stored item") {
		t.Fatalf("expected no-stored-item error, got %v", err)
	}
}

var errSendFailed = &fakeErr{"send failed"}
var errCollectFailed = &fakeErr{"collect failed"}

type fakeErr struct{ msg string }

func (e *fakeErr) Error() string { return e.msg }
