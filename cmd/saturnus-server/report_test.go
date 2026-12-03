package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"saturnus/internal/report"
	"saturnus/internal/review"
	"saturnus/internal/store"
)

func TestReportCommandNotConfigured(t *testing.T) {
	srv := &server{}
	if reply := srv.handleBotCommand("/sat report", review.MessageContext{}); reply.text != "Report module is not configured." {
		t.Fatalf("reply = %q", reply.text)
	}
	if reply := srv.handleBotCommand("/sat report status", review.MessageContext{}); reply.text != "Report module is not configured." {
		t.Fatalf("reply = %q", reply.text)
	}
}

func TestReportCommandDisabled(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &server{store: st, reports: report.New(st, nil, report.Config{Enabled: false})}
	if reply := srv.reportCommand([]string{"/sat", "report"}, "", review.MessageContext{}); !strings.Contains(reply.text, "disabled") {
		t.Fatalf("reply = %q", reply.text)
	}
}

func TestReportRecipientsCommands(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &server{store: st, reports: report.New(st, nil, report.Config{Enabled: true})}

	// Add a DM recipient via @mention (bot/@all excluded).
	msg := review.MessageContext{
		SenderOpenID: "ou_admin",
		Mentions:     []string{"ou_bob", "all"},
		MentionNames: map[string]string{"ou_bob": "Bob"},
		ChatType:     "p2p",
		ChatID:       "oc_admin",
	}
	reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add", "dm"}, "", msg)
	if !strings.Contains(reply.text, "ou_bob") || !strings.Contains(reply.text, "Bob") {
		t.Fatalf("add dm reply = %q", reply.text)
	}
	// Re-adding is idempotent.
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add", "dm"}, "", msg); !strings.Contains(reply.text, "already present") {
		t.Fatalf("re-add dm reply = %q", reply.text)
	}

	// Add a group recipient using the current chat inside a group.
	groupMsg := review.MessageContext{SenderOpenID: "ou_admin", ChatType: "group", ChatID: "oc_group"}
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add", "chat"}, "", groupMsg); !strings.Contains(reply.text, "oc_group") {
		t.Fatalf("add chat reply = %q", reply.text)
	}
	// Explicit chat_id outside the current chat is accepted (lark disabled, so
	// no membership validation is possible and none is attempted).
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add", "chat", "oc_other"}, "", review.MessageContext{SenderOpenID: "ou_admin"}); !strings.Contains(reply.text, "oc_other") {
		t.Fatalf("add explicit chat reply = %q", reply.text)
	}

	// List shows both kinds.
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients"}, "", msg); !strings.Contains(reply.text, "global dm ou_bob") || !strings.Contains(reply.text, "global chat oc_group") {
		t.Fatalf("list reply = %q", reply.text)
	}

	// Per-item recipient: same target can exist under an item scope.
	itemMsg := review.MessageContext{SenderOpenID: "ou_admin", ChatType: "p2p"}
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add", "dm", "org-a", "ou_bob"}, "", itemMsg); !strings.Contains(reply.text, "item org-a ou_bob") {
		t.Fatalf("add org-a dm reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add", "chat", "org-a", "oc_group"}, "", itemMsg); !strings.Contains(reply.text, "item org-a") {
		t.Fatalf("add org-a chat reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients"}, "", msg); !strings.Contains(reply.text, "org-a dm ou_bob") {
		t.Fatalf("list reply missing org-a row: %q", reply.text)
	}

	// Remove item-scoped dm and chat; global rows are untouched.
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "rm", "dm", "org-a", "ou_bob"}, "", msg); !strings.Contains(reply.text, "Removed dm recipient: item org-a ou_bob") {
		t.Fatalf("rm org-a dm reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "rm", "chat", "org-a", "oc_group"}, "", msg); !strings.Contains(reply.text, "Removed chat recipient: item org-a oc_group") {
		t.Fatalf("rm org-a chat reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients"}, "", msg); !strings.Contains(reply.text, "global dm ou_bob") || !strings.Contains(reply.text, "global chat oc_group") {
		t.Fatalf("global rows should survive item removal: %q", reply.text)
	}

	// Remove global dm and chat.
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "rm", "dm", "ou_bob"}, "", msg); !strings.Contains(reply.text, "Removed dm recipient: ou_bob") {
		t.Fatalf("rm dm reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "rm", "chat", "oc_group"}, "", msg); !strings.Contains(reply.text, "Removed chat recipient: oc_group") {
		t.Fatalf("rm chat reply = %q", reply.text)
	}
	// Removing a missing recipient errors.
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "rm", "dm", "ou_gone"}, "", msg); !strings.Contains(reply.text, "No stored dm recipient") {
		t.Fatalf("rm missing reply = %q", reply.text)
	}

	// Usage errors.
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add"}, "", msg); !strings.Contains(reply.text, "Usage:") {
		t.Fatalf("usage reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "bogus"}, "", msg); !strings.Contains(reply.text, "Usage:") {
		t.Fatalf("unknown subcommand reply = %q", reply.text)
	}
}

func TestReportRecipientsAddDMRequiresTarget(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &server{store: st, reports: report.New(st, nil, report.Config{Enabled: true})}
	msg := review.MessageContext{SenderOpenID: "ou_admin", ChatType: "p2p"}
	// No mention and no ou_ argument -> usage error.
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add", "dm"}, "", msg); !strings.Contains(reply.text, "Usage:") {
		t.Fatalf("reply = %q", reply.text)
	}
	// Explicit ou_ open_id works without a mention.
	if reply := srv.reportCommand([]string{"/sat", "report", "recipients", "add", "dm", "ou_carol"}, "", msg); !strings.Contains(reply.text, "ou_carol") {
		t.Fatalf("reply = %q", reply.text)
	}
}

func TestReportStatusCommand(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := report.Config{
		Enabled:            true,
		Interval:           15 * time.Minute,
		Collectors:         []string{"changes"},
		GlobalOpsToken:     "tok-test",
		CommandAllowedUser: []string{"ou_admin"},
	}
	srv := &server{store: st, reports: report.New(st, nil, cfg)}
	if _, err := st.AddReportItem("changes", "org-a", "", "", "", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	reply := srv.reportCommand([]string{"/sat", "report", "status"}, "", review.MessageContext{})
	for _, want := range []string{"enabled=true", "changes/org-a", "token", "ou_admin", "watermarks"} {
		if !strings.Contains(reply.text, want) {
			t.Fatalf("status reply missing %q: %s", want, reply.text)
		}
	}
}

func TestReportItemCommands(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &server{store: st, reports: report.New(st, nil, report.Config{Enabled: true, Collectors: []string{"changes"}})}
	msg := review.MessageContext{SenderOpenID: "ou_admin"}
	t.Setenv("OPS_KEY_A", "") // hermetic: the env-ref must not resolve in tests

	// Add with an env var reference; the reply never echoes a token.
	reply := srv.reportCommand([]string{"/sat", "report", "item", "add", "changes", "org-a", "--ops-token-env", "OPS_KEY_A", "--ops-base", "https://ops.a"}, "", msg)
	if !strings.Contains(reply.text, "Item added: changes/org-a") || !strings.Contains(reply.text, "⚠") {
		t.Fatalf("add item reply = %q", reply.text)
	}
	// Re-adding is idempotent.
	if reply := srv.reportCommand([]string{"/sat", "report", "item", "add", "changes", "org-a", "--ops-token-env", "OPS_KEY_A"}, "", msg); !strings.Contains(reply.text, "already present") {
		t.Fatalf("re-add item reply = %q", reply.text)
	}

	// Add a literal-token item; neither the reply nor the list shows the value.
	if reply := srv.reportCommand([]string{"/sat", "report", "item", "add", "changes", "org-b", "--ops-token", "tok-secret"}, "", msg); !strings.Contains(reply.text, "Item added: changes/org-b") || strings.Contains(reply.text, "tok-secret") {
		t.Fatalf("add literal-token item reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "item"}, "", msg); !strings.Contains(reply.text, "changes/org-a") || !strings.Contains(reply.text, "changes/org-b") ||
		strings.Contains(reply.text, "tok-secret") {
		t.Fatalf("item list reply = %q", reply.text)
	}

	// Both env-ref and literal together are rejected.
	if reply := srv.reportCommand([]string{"/sat", "report", "item", "add", "changes", "org-c", "--ops-token-env", "X", "--ops-token", "y"}, "", msg); !strings.Contains(reply.text, "either") {
		t.Fatalf("both-credentials reply = %q", reply.text)
	}
	// Unknown collector rejected.
	if reply := srv.reportCommand([]string{"/sat", "report", "item", "add", "bogus", "org-c"}, "", msg); !strings.Contains(reply.text, "Unknown report collector") {
		t.Fatalf("unknown collector reply = %q", reply.text)
	}
	// Unknown flag rejected.
	if reply := srv.reportCommand([]string{"/sat", "report", "item", "add", "changes", "org-c", "--bogus", "x"}, "", msg); !strings.Contains(reply.text, "Unknown item flag") {
		t.Fatalf("unknown flag reply = %q", reply.text)
	}

	// Remove.
	if reply := srv.reportCommand([]string{"/sat", "report", "item", "rm", "changes", "org-a"}, "", msg); !strings.Contains(reply.text, "Removed item: changes/org-a") {
		t.Fatalf("rm item reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "item", "rm", "changes", "org-a"}, "", msg); !strings.Contains(reply.text, "No stored item") {
		t.Fatalf("rm missing item reply = %q", reply.text)
	}
}

// writeChangesBin writes an executable shell script that behaves like chiron
// `changes -stdout`: it ignores the args and prints a fixed ChangesReport.
func writeChangesBin(t *testing.T, reportJSON string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-chiron")
	script := "#!/bin/sh\ncat <<'EOF'\n" + reportJSON + "\nEOF\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReportPreviewCommand(t *testing.T) {
	at := time.Now().Add(-time.Hour).Local()
	reportJSON := `{"org_id":"org-vsye","org_name":"Org Test","changes":[{"instance":{"instanceId":"in-1","instanceName":"Inst 1"},"actions":[{"action":"CREATE","status":7,"createTime":"` + at.Format("2006-01-02 15:04:05") + `"}]}]}`
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := report.Config{
		Enabled:    true,
		Interval:   15 * time.Minute,
		Timeout:    time.Minute,
		Collectors: []string{"changes"},
		ChironBin:  writeChangesBin(t, reportJSON),
	}
	srv := &server{store: st, reports: report.New(st, nil, cfg)}
	if _, err := st.AddReportItem("changes", "org-vsye", "", "tok-test", "", "ou_admin"); err != nil {
		t.Fatal(err)
	}

	since := at.Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	reply := srv.reportCommand([]string{"/sat", "report", "preview", "changes", "org-vsye", "--since", since}, "", review.MessageContext{})
	for _, want := range []string{"预览 changes/org-vsye", "只读未发送", "in-1", "CREATE", "ok"} {
		if !strings.Contains(reply.text, want) {
			t.Fatalf("preview reply missing %q: %s", want, reply.text)
		}
	}
	// Read-only: the first run must not have recorded a watermark.
	if wm, _ := st.ReportWatermark("org-vsye", "changes"); !wm.IsZero() {
		t.Fatalf("preview must not advance the watermark: %v", wm)
	}

	// Empty window renders the no-events message: a window after the event's
	// time (the fake bin always emits the same event; the collector drops
	// anything before since).
	recentSince := time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339)
	recentUntil := time.Now().UTC().Format(time.RFC3339)
	reply = srv.reportCommand([]string{"/sat", "report", "preview", "changes", "org-vsye", "--since", recentSince, "--until", recentUntil}, "", review.MessageContext{})
	if !strings.Contains(reply.text, "窗口内无事件") {
		t.Fatalf("empty-window reply = %q", reply.text)
	}
}

func TestReportPreviewCommandValidation(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &server{store: st, reports: report.New(st, nil, report.Config{Enabled: true, Collectors: []string{"changes"}})}
	if _, err := st.AddReportItem("changes", "org-a", "", "tok-test", "", "ou_admin"); err != nil {
		t.Fatal(err)
	}
	msg := review.MessageContext{}
	since := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)

	// Missing --since.
	if reply := srv.reportCommand([]string{"/sat", "report", "preview", "changes", "org-a"}, "", msg); !strings.Contains(reply.text, "--since") {
		t.Fatalf("missing-since reply = %q", reply.text)
	}
	// Bad --since.
	if reply := srv.reportCommand([]string{"/sat", "report", "preview", "changes", "org-a", "--since", "banana"}, "", msg); !strings.Contains(reply.text, "--since must be RFC3339") {
		t.Fatalf("bad-since reply = %q", reply.text)
	}
	// until not after since.
	if reply := srv.reportCommand([]string{"/sat", "report", "preview", "changes", "org-a", "--since", since, "--until", since}, "", msg); !strings.Contains(reply.text, "--until must be after --since") {
		t.Fatalf("bad-window reply = %q", reply.text)
	}
	// Unknown flag.
	if reply := srv.reportCommand([]string{"/sat", "report", "preview", "changes", "org-a", "--since", since, "--bogus", "x"}, "", msg); !strings.Contains(reply.text, "Unknown preview flag") {
		t.Fatalf("unknown-flag reply = %q", reply.text)
	}
	// Unknown collector.
	if reply := srv.reportCommand([]string{"/sat", "report", "preview", "bogus", "org-a", "--since", since}, "", msg); !strings.Contains(reply.text, "Unknown report collector") {
		t.Fatalf("unknown-collector reply = %q", reply.text)
	}
}

func TestReportSkipCommands(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &server{store: st, reports: report.New(st, nil, report.Config{Enabled: true, Collectors: []string{"changes"}})}
	msg := review.MessageContext{SenderOpenID: "ou_admin"}

	// Bare list with no rules.
	if reply := srv.reportCommand([]string{"/sat", "report", "skip"}, "", msg); !strings.Contains(reply.text, "No skip rules") {
		t.Fatalf("empty list reply = %q", reply.text)
	}
	// Add.
	if reply := srv.reportCommand([]string{"/sat", "report", "skip", "add", "changes", "STOP"}, "", msg); !strings.Contains(reply.text, "Skip rule added: changes/STOP") {
		t.Fatalf("add reply = %q", reply.text)
	}
	// Re-add is idempotent.
	if reply := srv.reportCommand([]string{"/sat", "report", "skip", "add", "changes", "STOP"}, "", msg); !strings.Contains(reply.text, "already present") {
		t.Fatalf("re-add reply = %q", reply.text)
	}
	// Unknown collector / empty action rejected.
	if reply := srv.reportCommand([]string{"/sat", "report", "skip", "add", "bogus", "STOP"}, "", msg); !strings.Contains(reply.text, "Unknown report collector") {
		t.Fatalf("unknown-collector reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "skip", "add", "changes", " "}, "", msg); !strings.Contains(reply.text, "action must not be empty") {
		t.Fatalf("empty-action reply = %q", reply.text)
	}
	// List shows it.
	if reply := srv.reportCommand([]string{"/sat", "report", "skip"}, "", msg); !strings.Contains(reply.text, "changes: STOP") {
		t.Fatalf("list reply = %q", reply.text)
	}
	// Status shows the rule.
	if reply := srv.reportCommand([]string{"/sat", "report", "status"}, "", msg); !strings.Contains(reply.text, "skip rules") || !strings.Contains(reply.text, "changes/STOP") {
		t.Fatalf("status reply missing skip rules: %q", reply.text)
	}
	// Remove.
	if reply := srv.reportCommand([]string{"/sat", "report", "skip", "rm", "changes", "STOP"}, "", msg); !strings.Contains(reply.text, "Removed skip rule: changes/STOP") {
		t.Fatalf("rm reply = %q", reply.text)
	}
	if reply := srv.reportCommand([]string{"/sat", "report", "skip", "rm", "changes", "STOP"}, "", msg); !strings.Contains(reply.text, "No stored skip rule") {
		t.Fatalf("rm missing reply = %q", reply.text)
	}
}
