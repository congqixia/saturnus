package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"saturnus/internal/lark"
	"saturnus/internal/review"
	"saturnus/internal/store"
)

func TestRefreshReplyIncludesUpdatedReviewsTable(t *testing.T) {
	for _, target := range []string{"rvw_open", "all"} {
		t.Run(target, func(t *testing.T) {
			st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			thread, err := st.GetOrCreateReviewThread("chat", "message", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, req := range []store.ReviewRequest{
				{ID: "rvw_open", ThreadID: thread.ID, Status: "succeeded", Repo: "a/b", PRNumber: 1, PRURL: "https://github.com/a/b/pull/1"},
				{ID: "rvw_merge", ThreadID: thread.ID, Status: "succeeded", Repo: "a/b", PRNumber: 2, PRURL: "https://github.com/a/b/pull/2"},
			} {
				if _, err := st.CreateReview(req); err != nil {
					t.Fatal(err)
				}
			}
			gh := filepath.Join(t.TempDir(), "gh")
			script := "#!/bin/sh\nif [ \"$3\" = 2 ]; then state=MERGED; else state=OPEN; fi\nprintf '{\"state\":\"%s\",\"title\":\"PR\",\"headRefOid\":\"abc\"}\\n' \"$state\"\n"
			if err := os.WriteFile(gh, []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			srv := &server{store: st, reviews: review.New(st, lark.New(lark.Config{}), review.Config{Enabled: true, AllowedUsers: []string{"ou_user"}, GHCli: gh})}
			reply := srv.handleBotCommand("/sat refresh "+target, review.MessageContext{SenderOpenID: "ou_user"})
			if reply.table == nil {
				t.Fatalf("missing reviews table: %+v", reply)
			}
			if !strings.Contains(reply.table.Description, "refreshed") && !strings.Contains(reply.table.Description, "Refreshed") {
				t.Fatalf("missing result: %q", reply.table.Description)
			}
			if !strings.Contains(reply.text, "rvw_open") {
				t.Fatalf("fallback missing review: %q", reply.text)
			}
			want := 2
			if target == "all" {
				want = 1
			}
			if len(reply.table.Rows) != want {
				t.Fatalf("rows=%#v want %d", reply.table.Rows, want)
			}
			if target == "all" && !strings.Contains(reply.table.Rows[0]["pr"].(string), `rvw\_open`) {
				t.Fatalf("archived review in active table: %#v", reply.table.Rows)
			}
		})
	}
}

func TestRefreshReplyNoActiveReviewsAndFailure(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := &server{store: st, reviews: review.New(st, lark.New(lark.Config{}), review.Config{Enabled: true, AllowedUsers: []string{"ou_user"}})}
	reply := srv.handleBotCommand("/sat refresh all", review.MessageContext{SenderOpenID: "ou_user"})
	if reply.table != nil || !strings.Contains(reply.text, "Refreshed 0") || !strings.Contains(reply.text, "No active reviews") {
		t.Fatalf("unexpected empty result: %+v", reply)
	}
	reply = srv.handleBotCommand("/sat refresh missing", review.MessageContext{SenderOpenID: "ou_user"})
	if reply.table != nil || !strings.Contains(reply.text, "Refresh failed") {
		t.Fatalf("unexpected failure: %+v", reply)
	}
}
