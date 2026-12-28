package review

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"saturnus/internal/lark"
	"saturnus/internal/store"
)

func sweepReview(t *testing.T, st *store.Store, n int, status string) store.ReviewRequest {
	t.Helper()
	thread, err := st.GetOrCreateReviewThread("chat", "msg", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	req, err := st.CreateReview(store.ReviewRequest{
		ID: fmt.Sprintf("rvw_%d", n), ThreadID: thread.ID, Status: status, Repo: "a/b", PRNumber: n,
		CreatedAt: time.Unix(int64(n), 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestRefreshAllContinuesAfterBusyAndFailedReviews(t *testing.T) {
	st := refreshStore(t)
	for i, status := range []string{"succeeded", "pending", "failed", "reviewing", "succeeded", "archived"} {
		sweepReview(t, st, i+1, status)
	}
	dir := t.TempDir()
	gh, calls := filepath.Join(dir, "gh"), filepath.Join(dir, "calls")
	script := `#!/bin/sh
echo "$3" >> "` + calls + `"
if [ "$3" = 3 ]; then exit 1; fi
echo '{"state":"OPEN","headRefOid":"abc"}'
`
	if err := os.WriteFile(gh, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	svc := New(st, &fakeLark{}, Config{Enabled: true, AllowedUsers: []string{"ou_me"}, GHCli: gh})
	msg := MessageContext{SenderOpenID: "ou_me"}
	if _, _, err := svc.Refresh("rvw_4", msg); !errors.Is(err, ErrSyncDeferred) {
		t.Fatalf("single refresh must report deferral, got %v", err)
	}
	reqs, results, err := svc.RefreshAll(msg)
	if err != nil || len(reqs) != 5 || len(results) != 5 {
		t.Fatalf("reqs=%d results=%+v err=%v", len(reqs), results, err)
	}
	text := svc.FormatRefreshAll(reqs, results)
	for _, want := range []string{"Refreshed 2 review(s), skipped 2, failed 1", "skipped (reviewing)", "skipped (pending)", "rvw_3 (a/b#3) status=failed error="} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	if got, err := os.ReadFile(calls); err != nil || string(got) != "5\n3\n1\n" {
		t.Fatalf("unexpected GitHub lookups: %q err=%v", got, err)
	}
	for _, req := range st.ListReviews("", true) {
		want := req.PRNumber == 1 || req.PRNumber == 5
		if refreshed := !req.RefreshedAt.IsZero(); refreshed != want {
			t.Fatalf("wrong refresh timestamp: %+v", req)
		}
	}
}

func TestRefreshAllAuthorizesBeforeScan(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		svc := New(nil, &fakeLark{}, Config{Enabled: enabled})
		if _, _, err := svc.RefreshAll(MessageContext{SenderOpenID: "ou_other"}); err == nil {
			t.Fatalf("unauthorized refresh accepted (enabled=%v)", enabled)
		}
	}
}

func TestRefreshAllDefersConcurrentWriteAndContinues(t *testing.T) {
	st := refreshStore(t)
	sweepReview(t, st, 2, "succeeded")
	newRefreshReview(t, st, "rvw_conflict", "succeeded", "fs-task")
	remote := &refreshLark{fakeLark: &fakeLark{enabled: true, task: lark.Task{GUID: "fs-task"}}}
	remote.afterUpdate = func() {
		if err := st.SetReviewResult("rvw_conflict", "lgtm", "new result"); err != nil {
			t.Fatal(err)
		}
	}
	svc := New(st, remote, Config{Enabled: true, AllowedUsers: []string{"ou_me"}, GHCli: fakeGHRefresh(t, "MERGED", "[]")})
	reqs, results, err := svc.RefreshAll(MessageContext{SenderOpenID: "ou_me"})
	if err != nil || len(results) != 2 || results[0].Skipped == "" || results[0].Archived || !results[1].Archived {
		t.Fatalf("reqs=%+v results=%+v err=%v", reqs, results, err)
	}
	saved, err := st.GetReview("rvw_conflict")
	if err != nil || saved.Summary != "new result" || saved.Status != "succeeded" {
		t.Fatalf("concurrent result overwritten: %+v %v", saved, err)
	}
}

func TestScheduledRefreshDelegatesOnlyActiveTaskPRs(t *testing.T) {
	st := refreshStore(t)
	for i, status := range []string{"open", "in_progress", "done", ""} {
		req := sweepReview(t, st, i+1, "succeeded")
		if status == "" {
			continue
		}
		task, err := st.CreateTask(store.Task{Title: "test", Status: status})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddTaskPR(store.TaskPR{TaskID: task.ID, Repo: req.Repo, PRNumber: req.PRNumber}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{Enabled: true, GHCli: fakeGHRefresh(t, "OPEN", "[]"), Repos: map[string]string{"a/b": "checkout"}, AllowedUsers: []string{"ou_me"}}
	svc := New(st, &fakeLark{}, cfg)
	reqs, results, err := svc.refreshAll(context.Background(), true)
	if err != nil || len(results) != 4 {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	for i, req := range reqs {
		if (results[i].Skipped != "") != (req.PRNumber <= 2) || results[i].Error != "" {
			t.Fatalf("wrong delegation for %s: %+v", req.ID, results[i])
		}
	}
	checkAll := func(_ []store.ReviewRequest, results []RefreshResult, err error) {
		t.Helper()
		if ok, _, _ := refreshCounts(results); err != nil || ok != 4 {
			t.Fatalf("expected all reviews to refresh, got %+v err=%v", results, err)
		}
	}
	checkAll(svc.RefreshAll(MessageContext{SenderOpenID: "ou_me"}))
	checkAll(svc.refreshAll(context.Background(), false))
	cfg.Repos = nil // A remote-only repo cannot be refreshed by Tasks.
	checkAll(New(st, &fakeLark{}, cfg).refreshAll(context.Background(), true))
}

func TestReviewRefreshSchedulerRepeatsAndCancelsLookup(t *testing.T) {
	New(nil, nil, Config{}).StartRefresh(context.Background(), time.Hour, false)()
	New(nil, nil, Config{Enabled: true}).StartRefresh(context.Background(), 0, false)()
	st := refreshStore(t)
	req := sweepReview(t, st, 1, "succeeded")
	dir := t.TempDir()
	gh, ready := filepath.Join(dir, "gh"), filepath.Join(dir, "ready")
	script := `#!/bin/sh
if [ -f "$0.first" ]; then
  echo ready > "` + ready + `"
  exec sleep 30
fi
touch "$0.first"
echo '{"state":"OPEN","headRefOid":"abc"}'
`
	if err := os.WriteFile(gh, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	svc := New(st, &fakeLark{}, Config{Enabled: true, GHCli: gh})
	stop := svc.StartRefresh(context.Background(), 10*time.Millisecond, false)
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second sweep never entered GitHub lookup")
		}
		time.Sleep(10 * time.Millisecond)
	}
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stop did not cancel and join the in-flight sweep")
	}
	saved, err := st.GetReview(req.ID)
	if err != nil || saved.PrHeadCommit != "abc" || saved.Status != "succeeded" || saved.RefreshedAt.IsZero() {
		t.Fatalf("unexpected scheduled refresh: %+v err=%v", saved, err)
	}
}
