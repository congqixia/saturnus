package review

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"saturnus/internal/lark"
	"saturnus/internal/store"
)

// fakeGHAuthor writes an executable "gh" stub whose `pr view` reports the given
// author login (plus a stable head commit), so requester resolution from the
// GitHub↔Feishu mapping can be exercised without a real GitHub CLI.
func fakeGHAuthor(t *testing.T, authorLogin string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "gh")
	content := "#!/bin/sh\nprintf '%s\\n' '{\"title\":\"T\",\"baseRefName\":\"main\",\"headRefOid\":\"abc123\",\"state\":\"OPEN\",\"author\":{\"login\":\"" + authorLogin + "\"}}'\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

// fakeGHCliTracked writes a "gh" stub that touches a marker file on every
// invocation. Tests use it to assert that the author lookup is (or is not) made.
func fakeGHCliTracked(t *testing.T, marker, authorLogin string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "gh")
	content := "#!/bin/sh\n: > " + marker + "\nprintf '%s\\n' '{\"title\":\"T\",\"baseRefName\":\"main\",\"headRefOid\":\"abc123\",\"state\":\"OPEN\",\"author\":{\"login\":\"" + authorLogin + "\"}}'\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

// recordLark wraps fakeLark and records every CreateTaskInput so tests can
// assert the task's assignees and followers.
type recordLark struct {
	*fakeLark
	created []lark.CreateTaskInput
}

func (r *recordLark) CreateTask(input lark.CreateTaskInput) (lark.Task, error) {
	r.created = append(r.created, input)
	return r.task, nil
}

func githubService(t *testing.T, st *store.Store, fake larkClient, gh string) *Service {
	t.Helper()
	return New(st, fake, Config{
		Enabled:      true,
		AllowedUsers: []string{"ou_admin", "ou_me"},
		Repos:        map[string]string{"a/b": t.TempDir()},
		GHCli:        gh,
	})
}

func TestSubmitRequesterFromGithubMapping(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fake := &recordLark{fakeLark: &fakeLark{enabled: true, task: lark.Task{GUID: "t_1", URL: "https://task"}}}
	svc := githubService(t, st, fake, fakeGHAuthor(t, "octo"))
	svc.cfg.CreateTask = true
	if _, err := svc.BindGithubUser("octo", "ou_octo", "Octo", "ou_admin"); err != nil {
		t.Fatal(err)
	}

	req, err := svc.Submit(MessageContext{
		Text:         "review https://github.com/a/b/pull/11",
		ChatID:       "oc_c",
		MessageID:    "om_1",
		SenderOpenID: "ou_admin",
		SenderName:   "Admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.RequesterOpenID != "ou_octo" {
		t.Fatalf("requester open_id = %q, want ou_octo (PR author's mapped user)", req.RequesterOpenID)
	}
	if req.RequesterName != "Octo" {
		t.Fatalf("requester name = %q, want Octo", req.RequesterName)
	}

	// The sender pasted the PR link but must not become the requester: they
	// follow the task instead.
	followers := st.ListReviewFollowers(req.ID)
	if len(followers) != 1 || followers[0].OpenID != "ou_admin" {
		t.Fatalf("followers = %#v, want [ou_admin]", followers)
	}

	// The Feishu task carries the mapped requester as assignee and the sender
	// as a follower, with the followers listed in the description.
	if len(fake.created) != 1 {
		t.Fatalf("expected 1 created task, got %d", len(fake.created))
	}
	task := fake.created[0]
	if len(task.MemberOpenIDs) != 1 || task.MemberOpenIDs[0] != "ou_octo" {
		t.Fatalf("task members = %#v, want [ou_octo]", task.MemberOpenIDs)
	}
	if len(task.FollowerOpenIDs) != 1 || task.FollowerOpenIDs[0] != "ou_admin" {
		t.Fatalf("task followers = %#v, want [ou_admin]", task.FollowerOpenIDs)
	}
	if !strings.Contains(task.Description, "followers=Admin") {
		t.Fatalf("task description missing followers line: %q", task.Description)
	}
}

func TestSubmitNoMatchingLinkFallsBackToSender(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := githubService(t, st, &fakeLark{enabled: true}, fakeGHAuthor(t, "octo"))
	// A mapping exists, but for a different author: "octo" has no link, so the
	// lookup runs and misses, and the sender stays the requester.
	if _, err := svc.BindGithubUser("someone-else", "ou_x", "X", "ou_admin"); err != nil {
		t.Fatal(err)
	}

	req, err := svc.Submit(MessageContext{
		Text:         "review https://github.com/a/b/pull/12",
		ChatID:       "oc_c",
		MessageID:    "om_1",
		SenderOpenID: "ou_admin",
		SenderName:   "Admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.RequesterOpenID != "ou_admin" {
		t.Fatalf("requester open_id = %q, want ou_admin (fallback to sender)", req.RequesterOpenID)
	}
	if len(st.ListReviewFollowers(req.ID)) != 0 {
		t.Fatalf("expected no followers without a mapping match, got %#v", st.ListReviewFollowers(req.ID))
	}
}

func TestSubmitMappedAuthorIsSenderNoFollowers(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fake := &recordLark{fakeLark: &fakeLark{enabled: true, task: lark.Task{GUID: "t_2", URL: "https://task"}}}
	svc := githubService(t, st, fake, fakeGHAuthor(t, "octo"))
	svc.cfg.CreateTask = true
	// The PR author's mapped Feishu user IS the command sender: the mapping
	// still wins (requester = sender) and there is nobody left to follow.
	if _, err := svc.BindGithubUser("octo", "ou_admin", "Admin", "ou_admin"); err != nil {
		t.Fatal(err)
	}

	req, err := svc.Submit(MessageContext{
		Text:         "review https://github.com/a/b/pull/13",
		ChatID:       "oc_c",
		MessageID:    "om_1",
		SenderOpenID: "ou_admin",
		SenderName:   "Admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.RequesterOpenID != "ou_admin" || req.RequesterName != "Admin" {
		t.Fatalf("requester = %q (%q), want ou_admin (Admin)", req.RequesterOpenID, req.RequesterName)
	}
	if len(st.ListReviewFollowers(req.ID)) != 0 {
		t.Fatalf("expected no followers when sender is the mapped requester, got %#v", st.ListReviewFollowers(req.ID))
	}
	if len(fake.created) != 1 || len(fake.created[0].FollowerOpenIDs) != 0 {
		t.Fatalf("task followers = %#v, want none", fake.created)
	}
}

func TestSubmitExplicitAttributionBecomesFollowerWhenMapped(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fake := &recordLark{fakeLark: &fakeLark{enabled: true, task: lark.Task{GUID: "t_3", URL: "https://task"}}}
	svc := githubService(t, st, fake, fakeGHAuthor(t, "octo"))
	svc.cfg.CreateTask = true
	if _, err := svc.BindGithubUser("octo", "ou_octo", "Octo", "ou_admin"); err != nil {
		t.Fatal(err)
	}

	// Even an explicit @zhang attribution must not displace the PR author's
	// mapped user: @zhang follows the task together with the sender.
	req, err := svc.Submit(MessageContext{
		Text:            "review https://github.com/a/b/pull/14 @zhang",
		ChatID:          "oc_c",
		MessageID:       "om_1",
		SenderOpenID:    "ou_admin",
		SenderName:      "Admin",
		RequesterOpenID: "ou_zhang",
		MentionNames:    map[string]string{"ou_zhang": "张三"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.RequesterOpenID != "ou_octo" {
		t.Fatalf("requester open_id = %q, want ou_octo (mapping wins over explicit attribution)", req.RequesterOpenID)
	}

	followers := st.ListReviewFollowers(req.ID)
	seen := map[string]string{}
	for _, f := range followers {
		seen[f.OpenID] = f.Name
	}
	if len(seen) != 2 || seen["ou_zhang"] != "张三" || seen["ou_admin"] != "Admin" {
		t.Fatalf("followers = %#v, want [ou_zhang(张三), ou_admin(Admin)]", followers)
	}
	got := map[string]bool{}
	for _, id := range fake.created[0].FollowerOpenIDs {
		got[id] = true
	}
	if !got["ou_zhang"] || !got["ou_admin"] || len(got) != 2 {
		t.Fatalf("task followers = %#v, want [ou_zhang, ou_admin]", fake.created[0].FollowerOpenIDs)
	}
}

func TestSubmitSkipsAuthorLookupWithoutMappings(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	marker := filepath.Join(t.TempDir(), "gh-called")
	svc := githubService(t, st, &fakeLark{enabled: true}, fakeGHCliTracked(t, marker, "octo"))
	req, err := svc.Submit(MessageContext{
		Text:         "review https://github.com/a/b/pull/15",
		ChatID:       "oc_c",
		MessageID:    "om_1",
		SenderOpenID: "ou_admin",
		SenderName:   "Admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if req.RequesterOpenID != "ou_admin" {
		t.Fatalf("requester open_id = %q, want ou_admin", req.RequesterOpenID)
	}
	// With no mappings the author lookup must not touch gh at all.
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("expected gh author lookup to be skipped when no mappings exist")
	}
}

func TestRetryAdoptsMappedRequesterForPlaceholder(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	thread, err := st.GetOrCreateReviewThread("oc_c", "om_1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Review created via the HTTP API without a requester -> "api" sentinel.
	if _, err := st.CreateReview(store.ReviewRequest{
		ID: "rvw_api2", ThreadID: thread.ID, Status: "failed",
		PRURL: "https://github.com/a/b/pull/1", Repo: "a/b", PRNumber: 1,
		RequesterOpenID: "api", Error: "boom",
	}); err != nil {
		t.Fatal(err)
	}

	svc := githubService(t, st, &fakeLark{enabled: true}, fakeGHAuthor(t, "octo"))
	if _, err := svc.BindGithubUser("octo", "ou_octo", "Octo", "ou_admin"); err != nil {
		t.Fatal(err)
	}

	retried, err := svc.Retry("rvw_api2", MessageContext{SenderOpenID: "ou_me", SenderName: "Me"})
	if err != nil {
		t.Fatal(err)
	}
	if retried.RequesterOpenID != "ou_octo" || retried.RequesterName != "Octo" {
		t.Fatalf("placeholder requester not replaced by mapping: open=%q name=%q", retried.RequesterOpenID, retried.RequesterName)
	}
	// The retrying sender follows the review.
	followers := st.ListReviewFollowers("rvw_api2")
	if len(followers) != 1 || followers[0].OpenID != "ou_me" {
		t.Fatalf("followers = %#v, want [ou_me]", followers)
	}
}

func TestBindGithubUserNormalizesAndResolvesName(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Upper case, whitespace and "@" are canonicalized; the display name is
	// resolved from the contact API when not supplied.
	svc := New(st, &fakeLark{enabled: true, userName: "Octo Cat"}, Config{})
	bound, err := svc.BindGithubUser(" @Octo ", "ou_octo", "", "ou_admin")
	if err != nil {
		t.Fatal(err)
	}
	if bound.GithubID != "octo" {
		t.Fatalf("normalized github id = %q, want octo", bound.GithubID)
	}
	if bound.LarkName != "Octo Cat" {
		t.Fatalf("resolved lark name = %q, want Octo Cat", bound.LarkName)
	}

	// Unbind with or without normalization removes the same mapping.
	if err := svc.UnbindGithubUser("OCTO"); err != nil {
		t.Fatalf("unbind: %v", err)
	}
	if len(svc.ListGithubUserLinks()) != 0 {
		t.Fatal("expected empty mapping after unbind")
	}
	if _, err := svc.BindGithubUser("", "ou_x", "", "ou_admin"); err == nil {
		t.Fatal("expected error for empty github id")
	}
	if _, err := svc.BindGithubUser("octo", "", "", "ou_admin"); err == nil {
		t.Fatal("expected error for empty lark open_id")
	}
}

func TestListGithubUserLinks(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := New(st, &fakeLark{enabled: true}, Config{})
	if len(svc.ListGithubUserLinks()) != 0 {
		t.Fatal("expected empty mapping list")
	}
	for _, link := range []struct {
		github, open string
	}{
		{"octo", "ou_octo"},
		{"dev", "ou_dev"},
	} {
		if _, err := svc.BindGithubUser(link.github, link.open, "", "ou_admin"); err != nil {
			t.Fatal(err)
		}
	}
	links := svc.ListGithubUserLinks()
	if len(links) != 2 {
		t.Fatalf("links = %#v, want 2", links)
	}
	seen := map[string]string{}
	for _, l := range links {
		seen[l.GithubID] = l.LarkOpenID
	}
	if seen["octo"] != "ou_octo" || seen["dev"] != "ou_dev" {
		t.Fatalf("unexpected links: %#v", seen)
	}
}

func TestFollowerCandidatesResolveNamesViaContact(t *testing.T) {
	fake := &fakeLark{enabled: true, userName: "Resolved"}
	svc := &Service{lark: fake, cfg: Config{}}
	got := svc.followerCandidates(MessageContext{
		SenderOpenID:    "ou_s",
		RequesterOpenID: "ou_e",
		MentionNames:    map[string]string{"ou_e": ""},
	})
	if len(got) != 2 {
		t.Fatalf("followers = %#v, want 2", got)
	}
	if fake.userCalls != 2 {
		t.Fatalf("expected 2 contact lookups for empty names, got %d", fake.userCalls)
	}
	for _, f := range got {
		if f.Name != "Resolved" {
			t.Fatalf("follower %s name = %q, want Resolved", f.OpenID, f.Name)
		}
	}
}

func TestBindGithubUserAutoFetchFromFeishu(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// With GithubCustomField configured, an empty github id reads the login
	// from the user's Feishu contact record instead of erroring.
	fake := &fakeLark{enabled: true, customAttr: "@Octo "}
	svc := New(st, fake, Config{GithubCustomField: "Github ID"})
	bound, err := svc.BindGithubUser("", "ou_octo", "", "ou_admin")
	if err != nil {
		t.Fatal(err)
	}
	if bound.GithubID != "octo" {
		t.Fatalf("auto-fetched github id = %q, want octo", bound.GithubID)
	}
	if bound.LarkOpenID != "ou_octo" {
		t.Fatalf("lark open_id = %q, want ou_octo", bound.LarkOpenID)
	}
}

func TestBindGithubUserAutoFetchEmptyValue(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// The contact record has no login on the custom field: the bind fails with
	// the same "empty github id" guidance instead of binding a blank login.
	svc := New(st, &fakeLark{enabled: true, customAttr: "  "}, Config{GithubCustomField: "Github ID"})
	if _, err := svc.BindGithubUser("", "ou_octo", "", "ou_admin"); err == nil {
		t.Fatal("expected error when the Feishu custom field value is empty")
	}
}

func TestSyncGithubUserLinks(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fake := &fakeLark{enabled: true, users: []lark.ContactUser{
		{OpenID: "ou_octo", Name: "Octo", CustomAttrs: map[string]string{"fld_github": "octo"}},
		{OpenID: "ou_dev", Name: "Dev", CustomAttrs: map[string]string{"fld_github": "@Dev "}},
		{OpenID: "ou_none", Name: "None", CustomAttrs: map[string]string{"fld_github": ""}},
		{OpenID: "ou_missing", Name: "Missing", CustomAttrs: map[string]string{}},
	}}
	svc := New(st, fake, Config{GithubCustomField: "Github ID"})

	bound, skipped, err := svc.SyncGithubUserLinks("ou_admin")
	if err != nil {
		t.Fatal(err)
	}
	if bound != 2 || skipped != 2 {
		t.Fatalf("sync counts = bound %d skipped %d, want 2/2", bound, skipped)
	}
	links := svc.ListGithubUserLinks()
	if len(links) != 2 {
		t.Fatalf("links = %#v, want 2", links)
	}
	seen := map[string]string{}
	for _, l := range links {
		seen[l.GithubID] = l.LarkOpenID
	}
	if seen["octo"] != "ou_octo" || seen["dev"] != "ou_dev" {
		t.Fatalf("unexpected links: %#v", seen)
	}

	// Re-syncing upserts (no duplicates) and reports the same counts.
	bound2, _, err := svc.SyncGithubUserLinks("ou_admin")
	if err != nil {
		t.Fatal(err)
	}
	if bound2 != 2 || len(svc.ListGithubUserLinks()) != 2 {
		t.Fatalf("re-sync bound=%d links=%d, want 2/2", bound2, len(svc.ListGithubUserLinks()))
	}
}

func TestSyncGithubUserLinksRequiresField(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Without GithubCustomField configured the sync refuses to run, and with a
	// disabled lark client it errors too.
	svc := New(st, &fakeLark{enabled: true}, Config{})
	if _, _, err := svc.SyncGithubUserLinks("ou_admin"); err == nil {
		t.Fatal("expected error when github custom field is not configured")
	}
	svc = New(st, &fakeLark{enabled: false}, Config{GithubCustomField: "Github ID"})
	if _, _, err := svc.SyncGithubUserLinks("ou_admin"); err == nil {
		t.Fatal("expected error when lark client is disabled")
	}
}
