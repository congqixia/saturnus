package report

import (
	"strings"
	"testing"
	"time"

	"saturnus/internal/store"
)

func TestRecipientsDefaultToCommandUsers(t *testing.T) {
	cfg := testConfig()
	cfg.RecipientOpenIDs = nil
	cfg.RecipientChatIDs = nil
	svc, st, _ := newTestService(t, cfg, nil)

	recs, err := svc.recipients("org-a")
	if err != nil {
		t.Fatal(err)
	}
	want := []Recipient{{Type: "open_id", ID: "ou_admin", Source: SourceDefault}}
	if len(recs) != 1 || recs[0] != want[0] {
		t.Fatalf("recipients = %#v, want %#v", recs, want)
	}
	_ = st
}

func TestRecipientsEnvFallback(t *testing.T) {
	cfg := testConfig()
	cfg.RecipientOpenIDs = []string{"ou_env"}
	cfg.RecipientChatIDs = []string{"oc_env_chat"}
	svc, _, _ := newTestService(t, cfg, nil)

	recs, err := svc.recipients("org-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("recipients = %#v", recs)
	}
	if recs[0].ID != "ou_env" || recs[0].Source != SourceEnv {
		t.Fatalf("dm = %#v", recs[0])
	}
	if recs[1].ID != "oc_env_chat" || recs[1].Source != SourceEnv {
		t.Fatalf("chat = %#v", recs[1])
	}
}

func TestRecipientsStoreWinsPerKind(t *testing.T) {
	cfg := testConfig()
	cfg.RecipientOpenIDs = []string{"ou_env"}
	svc, st, _ := newTestService(t, cfg, nil)

	// Global store dm wins over env dm; chat falls back to env.
	if _, err := st.AddReportRecipient("", "dm", "ou_stored", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	recs, err := svc.recipients("org-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].ID != "ou_stored" || recs[0].Source != SourceStore {
		t.Fatalf("recipients = %#v, want stored dm only", recs)
	}

	// Global store chat enables group delivery from the stored list.
	if _, err := st.AddReportRecipient("", "chat", "oc_stored", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	recs, err = svc.recipients("org-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[1].ID != "oc_stored" || recs[1].Source != SourceStore {
		t.Fatalf("recipients = %#v", recs)
	}
}

func TestRecipientsPerOrgWinsOverGlobal(t *testing.T) {
	cfg := testConfig()
	svc, st, _ := newTestService(t, cfg, nil)
	// Global recipients + an org-specific list for org-a.
	if _, err := st.AddReportRecipient("", "dm", "ou_global", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReportRecipient("", "chat", "oc_global", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReportRecipient("org-a", "dm", "ou_orga", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReportRecipient("org-a", "chat", "oc_orga", "ou_admin"); err != nil {
		t.Fatal(err)
	}

	// org-a resolves only its own list.
	recs, err := svc.recipients("org-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].ID != "ou_orga" || recs[1].ID != "oc_orga" {
		t.Fatalf("org-a recipients = %#v", recs)
	}
	if recs[0].Source != SourceStore || recs[1].Source != SourceStore {
		t.Fatalf("org-a recipients should be SourceStore: %#v", recs)
	}

	// Another org without its own list falls back to the global store list.
	recs, err = svc.recipients("org-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].ID != "ou_global" || recs[1].ID != "oc_global" {
		t.Fatalf("org-b recipients = %#v", recs)
	}
}

func TestRecipientsPerOrgDMWithoutChatKeepsGlobalChat(t *testing.T) {
	cfg := testConfig()
	svc, st, _ := newTestService(t, cfg, nil)
	if _, err := st.AddReportRecipient("", "chat", "oc_global", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddReportRecipient("org-a", "dm", "ou_orga", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	// org-a DM comes from its own list; chat falls back to the global list.
	recs, err := svc.recipients("org-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || recs[0].ID != "ou_orga" || recs[1].ID != "oc_global" {
		t.Fatalf("recipients = %#v", recs)
	}
}

func TestRecipientsReportModeGroupsOptIn(t *testing.T) {
	cfg := testConfig()
	cfg.ReportModeGroups = true
	svc, st, _ := newTestService(t, cfg, nil)
	if _, err := st.SetChatMode("oc_report", store.ChatModeReport); err != nil {
		t.Fatal(err)
	}

	recs, err := svc.recipients("org-a")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range recs {
		if r.ID == "oc_report" && r.Type == "chat_id" {
			found = true
		}
	}
	if !found {
		t.Fatalf("report-mode group not included: %#v", recs)
	}
}

func TestRecipientsOffByDefaultForReportModeGroups(t *testing.T) {
	cfg := testConfig() // ReportModeGroups defaults false
	svc, st, _ := newTestService(t, cfg, nil)
	if _, err := st.SetChatMode("oc_report", store.ChatModeReport); err != nil {
		t.Fatal(err)
	}
	recs, err := svc.recipients("org-a")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		if r.ID == "oc_report" {
			t.Fatalf("report-mode group included without opt-in: %#v", recs)
		}
	}
}

func TestRenderReportGroupsNewestFirstAndBounds(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	var events []Event
	for i := 0; i < maxEventsInReport+10; i++ {
		events = append(events, testEvent("org-a", "in-1", "CREATE",
			base.Add(time.Duration(i)*time.Minute)))
	}
	events = append(events, testEvent("org-b", "in-2", "STOP", base))

	text := renderReport(events)
	if !strings.Contains(text, "org-a") || !strings.Contains(text, "org-b") {
		t.Fatalf("report missing orgs:\n%s", text)
	}
	if !strings.Contains(text, "更早的") {
		t.Fatalf("report missing overflow line:\n%s", text)
	}
	// Orgs are listed alphabetically; each block's newest event appears first.
	orgA := strings.Index(text, "org-a")
	orgB := strings.Index(text, "org-b")
	if orgA == -1 || orgB == -1 || orgA > orgB {
		t.Fatalf("org-a should sort before org-b: %d vs %d", orgA, orgB)
	}
	if !strings.Contains(text, "status=ok") {
		t.Fatalf("report missing ok status label:\n%s", text)
	}
}

func TestStatusLabel(t *testing.T) {
	if got := statusLabel(7); got != "ok" {
		t.Fatalf("statusLabel(7) = %q", got)
	}
	if got := statusLabel(5); got != "5" {
		t.Fatalf("statusLabel(5) = %q", got)
	}
}
