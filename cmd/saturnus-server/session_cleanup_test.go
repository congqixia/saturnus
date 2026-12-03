package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"saturnus/internal/lark"
	"saturnus/internal/review"
	"saturnus/internal/store"
)

func TestCleanupCommandBackfillsLegacyArchives(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_, err = st.RegisterWorker(store.Agent{ID: "owner"}, store.WorkerCapabilities{SessionCleanup: true})
	if err != nil {
		t.Fatal(err)
	}
	thread, err := st.GetOrCreateReviewThread("chat", "root", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\ncase \"$3\" in\n1|5) echo '{\"state\":\"MERGED\"}';;\n2) echo '{\"state\":\"CLOSED\"}';;\n*) exit 1;;\nesac\n"), 0755); err != nil {
		t.Fatal(err)
	}
	svc := review.New(st, lark.New(lark.Config{}), review.Config{Enabled: true, ReviewerOpenID: "reviewer", GHCli: gh})
	srv := server{reviews: svc}
	create := func(id, status string, num int) {
		t.Helper()
		_, err := st.CreateReview(store.ReviewRequest{ID: id, ThreadID: thread.ID, Repo: "org/repo", PRNumber: num, WorkerID: "owner", SessionID: "ses_" + id, Status: status})
		if err != nil {
			t.Fatal(err)
		}
	}
	create("merged", "archived", 1)
	create("closed", "archived", 2)
	create("unknown", "archived", 3)
	create("succeeded", "succeeded", 4)
	create("busy", "archived", 5)
	if _, err := st.CreateReaction(store.ReviewReaction{ReviewID: "busy", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	send := func(cmd, user string) string {
		return srv.handleBotCommand("/sat clean-sessions "+cmd, review.MessageContext{SenderOpenID: user}).text
	}
	if out := send("all", "outsider"); !strings.Contains(out, "not the reviewer") {
		t.Fatal(out)
	}
	if out := send("succeeded", "reviewer"); !strings.Contains(out, "requires an archived review") {
		t.Fatal(out)
	}
	if out := send("all", "reviewer"); !strings.Contains(out, "Queued 1 ") || !strings.Contains(out, "could not verify") {
		t.Fatal(out)
	}
	if out := send("merged", "reviewer"); !strings.Contains(out, "Queued 0 ") {
		t.Fatal(out)
	}
	for _, id := range []string{"closed", "succeeded", "unknown", "busy"} {
		req, err := st.GetReview(id)
		if err != nil || req.SessionID == "" {
			t.Fatalf("lost session for %s: %v", id, err)
		}
	}
	ctx := context.Background()
	now := time.Now()
	claim := func(worker string, at time.Time, want int) {
		t.Helper()
		batch, err := st.ClaimSessionCleanups(ctx, worker, at, true)
		if err != nil || len(batch) != want || want == 1 && (batch[0].ReviewID != "merged") {
			t.Fatalf("unexpected batch %+v err=%v", batch, err)
		}
	}
	claim("other", now, 0)
	claim("owner", now, 1)
	if err := st.FinishSessionCleanup(ctx, "other", "merged", 0, true); err != nil {
		t.Fatal(err)
	}
	claim("owner", now, 0)
	claim("owner", now.Add(time.Hour), 1) // lost ACK
	if err := st.FinishSessionCleanup(ctx, "owner", "merged", 0, false); err != nil {
		t.Fatal(err)
	}
	claim("owner", now.Add(2*time.Hour), 1)
	if err := st.FinishSessionCleanup(ctx, "owner", "merged", 0, true); err != nil {
		t.Fatal(err)
	}
	claim("owner", now.Add(3*time.Hour), 0)

	// Only an explicit review ID reopens completed jobs. A late acknowledgement
	// for the first pass cannot complete the operator's new pass.
	if out := send("all", "reviewer"); !strings.Contains(out, "Queued 0 ") {
		t.Fatal(out)
	}
	if out := send("merged", "reviewer"); !strings.Contains(out, "Queued 1 ") {
		t.Fatal(out)
	}
	if out := send("merged", "reviewer"); !strings.Contains(out, "Queued 0 ") {
		t.Fatal(out)
	}
	if batch, err := st.ClaimSessionCleanups(ctx, "owner", now, false); err != nil || len(batch) != 0 {
		t.Fatalf("legacy worker received repeat pass: %+v, %v", batch, err)
	}
	batch, err := st.ClaimSessionCleanups(ctx, "owner", now, true)
	if err != nil || len(batch) != 1 || batch[0].Pass != 1 {
		t.Fatalf("forced cleanup: %+v, %v", batch, err)
	}
	if out := send("merged", "reviewer"); !strings.Contains(out, "Queued 0 ") {
		t.Fatal(out)
	}
	if err := st.FinishSessionCleanup(ctx, "owner", "merged", 0, true); err != nil {
		t.Fatal(err)
	}
	claim("owner", now.Add(time.Hour), 1)
	if err := st.FinishSessionCleanup(ctx, "owner", "merged", 1, true); err != nil {
		t.Fatal(err)
	}
	claim("owner", now.Add(2*time.Hour), 0)
	if out := send("all", "reviewer"); !strings.Contains(out, "Queued 0 ") {
		t.Fatal(out)
	}
}
