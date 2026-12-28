package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"saturnus/internal/lark"
	"saturnus/internal/review"
	"saturnus/internal/store"
)

func TestSummaryTime(t *testing.T) {
	now := time.Date(2026, 12, 28, 9, 26, 0, 0, time.FixedZone("UTC+8", 8*3600))
	for _, tc := range []struct {
		at   time.Time
		ago  bool
		want string
	}{
		{time.Time{}, true, "—"},
		{now.Add(-26 * time.Minute).UTC(), false, "09:00 <font color=grey>(26m)</font>"},
		{now.Add(-12 * time.Minute), true, "09:14 <font color=grey>(12m前)</font>"},
		{now.Add(-89 * time.Minute), true, "07:57 <font color=grey>(1h29m前)</font>"},
		{now.Add(-42*time.Hour - 26*time.Minute), false, "12-26 15:00 <font color=grey>(1d18h)</font>"},
		{now.AddDate(-1, 0, 0), true, "2025-12-28 09:26 <font color=grey>(365d0h前)</font>"},
		{now.Add(time.Minute), true, "09:27"},
	} {
		if got := summaryTime(tc.at, now, tc.ago); got != tc.want {
			t.Errorf("summaryTime(%v) = %q, want %q", tc.at, got, tc.want)
		}
	}
}

func TestReviewSummaryPagesAndEscaping(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	thread, err := st.GetOrCreateReviewThread("chat", "message", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= 31; n++ {
		_, err := st.CreateReview(store.ReviewRequest{
			ThreadID: thread.ID, Repo: "a/b", PRNumber: n,
			Title:     "修复 [链接](url)\n<at id=all></at> " + strings.Repeat("长", 130),
			CreatedAt: time.Now().Add(-time.Duration(n) * time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	srv := &server{store: st, reviews: review.New(st, lark.New(lark.Config{}), review.Config{Enabled: true})}
	reply := srv.handleBotCommand("/sat reviews", review.MessageContext{})
	table := reply.table
	if table == nil || table.PageSize != 5 || !table.AutoHeight || len(table.Rows) != 30 || !strings.Contains(table.Title, "30 / 31") {
		t.Fatalf("unexpected review summary: %+v", table)
	}
	want := []string{"PR", "状态", "请求人", "执行节点", "创建时间", "上次更新"}
	if len(table.Columns) != len(want) {
		t.Fatal(table.Columns)
	}
	for i, col := range table.Columns {
		if col.Display != want[i] || table.Rows[0][col.Name] == nil {
			t.Fatalf("column %d: %+v", i, col)
		}
	}
	cell := table.Rows[0]["pr"].(string)
	if !strings.HasPrefix(cell, "[a/b#1](https://github.com/a/b/pull/1)\nrvw\\_") ||
		!strings.Contains(cell, `<font color=grey>修复 \[链接\](url)`) ||
		strings.Contains(cell, "<at") || !strings.HasSuffix(cell, "…</font>") {
		t.Fatalf("unsafe or incomplete summary: %s", cell)
	}
	if !strings.Contains(reply.text, "a/b#30 ") || strings.Contains(reply.text, "a/b#31 ") {
		t.Fatal(reply.text)
	}
}

func TestTaskAndPRSummaryLimits(t *testing.T) {
	taskServer, st := newTasksTestServer(t, nil)
	defer st.Close()
	prServer := testPRServer(t)
	for n := 1; n <= 31; n++ {
		if _, err := taskServer.tasks.CreateIndependent("Example task", ""); err != nil {
			t.Fatal(err)
		}
		if _, err := prServer.store.TrackPullRequest(context.Background(), "a/b", n); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		srv             *server
		command, prefix string
	}{
		{taskServer, "/sat tasks", "tsk_"},
		{prServer, "/sat prs", "pr_"},
	} {
		reply := tc.srv.handleBotCommand(tc.command, review.MessageContext{})
		table := reply.table
		if table == nil || table.PageSize != 5 || len(table.Rows) != 30 || !strings.Contains(table.Title, "30 / 31") {
			t.Fatalf("%s: unexpected summary: %+v", tc.command, table)
		}
		if count := strings.Count(reply.text, tc.prefix); count != 30 {
			t.Fatalf("%s: got %d records in text fallback, want 30", tc.command, count)
		}
	}
}
