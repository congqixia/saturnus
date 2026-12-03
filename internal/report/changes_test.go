package report

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeFixtureBin writes an executable shell script that behaves like chiron
// for the given org: it dumps CHIRON_OPS_TOKEN/BASE to the file named by
// REPORT_ENV_DUMP (when set) and then prints report to stdout.
func writeFixtureBin(t *testing.T, report string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-chiron")
	script := "#!/bin/sh\n" +
		"if [ -n \"$REPORT_ENV_DUMP\" ]; then\n" +
		"  printf '%s\\n' \"$CHIRON_OPS_TOKEN\" > \"$REPORT_ENV_DUMP\"\n" +
		"  printf '%s\\n' \"$CHIRON_OPS_BASE\" >> \"$REPORT_ENV_DUMP\"\n" +
		"fi\n" +
		"cat <<'EOF'\n" + report + "\nEOF\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestChangesCollectorParsesReportAndInjectsEnv(t *testing.T) {
	now := time.Now()
	reportJSON := `{
	  "org_id": "org-a",
	  "org_name": "Org Alpha",
	  "after": "` + now.Add(-time.Hour).UTC().Format(time.RFC3339) + `",
	  "until": "` + now.UTC().Format(time.RFC3339) + `",
	  "changes": [
	    {
	      "instance": {"instanceId": "in-1", "instanceName": "prod-shard"},
	      "actions": [
	        {
	          "jobId": "j1", "instanceId": "in-1", "action": "MODIFY_CU", "status": 7,
	          "createTime": "` + now.Format("2006-01-02 15:04:05") + `",
	          "oldClassId": "c-small", "newClassId": "c-large",
	          "sourceReplica": "1", "replica": "2"
	        },
	        {
	          "jobId": "j2", "instanceId": "in-1", "action": "CREATE", "status": 7,
	          "createTime": "` + now.Format("2006-01-02 15:04:05") + `"
	        }
	      ]
	    },
	    {
	      "instance": {"instanceId": "in-2", "instanceName": ""},
	      "actions": [
	        {
	          "jobId": "j3", "instanceId": "in-2", "action": "STOP", "status": 5,
	          "createTime": "` + now.Format("2006-01-02 15:04:05") + `"
	        }
	      ]
	    }
	  ]
	}`

	envDump := filepath.Join(t.TempDir(), "env-dump.txt")
	t.Setenv("REPORT_ENV_DUMP", envDump)

	col := &changesCollector{bin: writeFixtureBin(t, reportJSON), item: Item{
		ID:  "org-a",
		Ops: OpsCredentials{Token: "tok-secret", Base: "https://ops.example"},
	}}
	since := now.Add(-time.Hour)
	until := now
	events, err := col.Collect(context.Background(), since, until)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d: %#v", len(events), events)
	}

	// Child process must have received the report-owned token/base.
	raw, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 || lines[0] != "tok-secret" || lines[1] != "https://ops.example" {
		t.Fatalf("child env dump = %q, want tok-secret / https://ops.example", raw)
	}

	// Event fields and summaries.
	e0 := events[0]
	if e0.Source != "changes" || e0.OrgID != "org-a" || e0.OrgName != "Org Alpha" ||
		e0.InstanceID != "in-1" || e0.InstanceName != "prod-shard" || e0.Action != "MODIFY_CU" ||
		e0.Status != 7 {
		t.Fatalf("unexpected event: %#v", e0)
	}
	if want := "class c-small→c-large, replica 1→2"; e0.Change != want {
		t.Fatalf("change summary = %q, want %q", e0.Change, want)
	}
	if events[1].Change != "CREATE" {
		t.Fatalf("plain action summary = %q, want CREATE", events[1].Change)
	}
	if events[2].Status != 5 {
		t.Fatalf("event status = %d, want 5", events[2].Status)
	}
	// Dedup keys are distinct per event.
	seen := map[string]bool{}
	for _, e := range events {
		if seen[e.DedupKey()] {
			t.Fatalf("duplicate dedup key %q", e.DedupKey())
		}
		seen[e.DedupKey()] = true
	}
}

func TestChangesCollectorDropsActionsBeforeSince(t *testing.T) {
	now := time.Now()
	since := now.Add(-30 * time.Minute)
	old := since.Add(-time.Minute).Format("2006-01-02 15:04:05")
	fresh := now.Format("2006-01-02 15:04:05")
	reportJSON := `{
	  "org_id": "org-a", "org_name": "",
	  "after": "` + since.UTC().Format(time.RFC3339) + `",
	  "until": "` + now.UTC().Format(time.RFC3339) + `",
	  "changes": [
	    {"instance": {"instanceId": "in-1"}, "actions": [
	      {"action": "OLD", "status": 7, "createTime": "` + old + `"},
	      {"action": "NEW", "status": 7, "createTime": "` + fresh + `"},
	      {"action": "EMPTY", "status": 7, "createTime": ""}
	    ]}
	  ]
	}`
	col := &changesCollector{bin: writeFixtureBin(t, reportJSON), item: Item{ID: "org-a"}}
	events, err := col.Collect(context.Background(), since, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Action != "NEW" {
		t.Fatalf("expected only the fresh action, got %#v", events)
	}
}

func TestChangesCollectorFailures(t *testing.T) {
	// Nonzero exit surfaces the stderr.
	bad := filepath.Join(t.TempDir(), "bad-chiron")
	if err := os.WriteFile(bad, []byte("#!/bin/sh\necho boom >&2\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	col := &changesCollector{bin: bad, item: Item{ID: "org-a"}}
	if _, err := col.Collect(context.Background(), time.Now().Add(-time.Hour), time.Now()); err == nil ||
		!strings.Contains(err.Error(), "boom") {
		t.Fatalf("expected stderr-surfacing error, got %v", err)
	}

	// Empty stdout is a collect error.
	empty := filepath.Join(t.TempDir(), "empty-chiron")
	if err := os.WriteFile(empty, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	col = &changesCollector{bin: empty, item: Item{ID: "org-a"}}
	if _, err := col.Collect(context.Background(), time.Now().Add(-time.Hour), time.Now()); err == nil ||
		!strings.Contains(err.Error(), "empty report") {
		t.Fatalf("expected empty-report error, got %v", err)
	}

	// Invalid JSON on stdout is a decode error.
	badJSON := filepath.Join(t.TempDir(), "badjson-chiron")
	if err := os.WriteFile(badJSON, []byte("#!/bin/sh\necho 'not-json'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	col = &changesCollector{bin: badJSON, item: Item{ID: "org-a"}}
	if _, err := col.Collect(context.Background(), time.Now().Add(-time.Hour), time.Now()); err == nil ||
		!strings.Contains(err.Error(), "decode report") {
		t.Fatalf("expected decode error, got %v", err)
	}
}

func TestParseActionTime(t *testing.T) {
	if _, ok := parseActionTime(""); ok {
		t.Fatal("empty action time should parse to false")
	}
	if _, ok := parseActionTime("not-a-time"); ok {
		t.Fatal("garbage action time should parse to false")
	}
	ts, ok := parseActionTime("2026-11-25 10:00:00")
	if !ok || ts.Year() != 2026 || ts.Month() != 11 || ts.Day() != 25 {
		t.Fatalf("parsed %v (ok=%v)", ts, ok)
	}
}
