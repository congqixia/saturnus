package store

import (
	"errors"
	"testing"
)

func TestGithubUserLinkCRUD(t *testing.T) {
	st, err := Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if st.GithubUserLinkCount() != 0 {
		t.Fatalf("expected empty mapping, count=%d", st.GithubUserLinkCount())
	}

	bound, err := st.BindGithubUserLink(GithubUserLink{
		GithubID:   "author",
		LarkOpenID: "ou_zhang",
		LarkName:   "张三",
		BoundBy:    "ou_admin",
	})
	if err != nil {
		t.Fatal(err)
	}
	if bound.GithubID != "author" || bound.LarkOpenID != "ou_zhang" {
		t.Fatalf("bound = %#v", bound)
	}
	if st.GithubUserLinkCount() != 1 {
		t.Fatalf("count = %d, want 1", st.GithubUserLinkCount())
	}

	got, err := st.GetGithubUserLink("author")
	if err != nil {
		t.Fatal(err)
	}
	if got.LarkOpenID != "ou_zhang" || got.LarkName != "张三" || got.BoundBy != "ou_admin" {
		t.Fatalf("get = %#v", got)
	}

	// Rebind updates in place.
	if _, err := st.BindGithubUserLink(GithubUserLink{GithubID: "author", LarkOpenID: "ou_wang", LarkName: "王五", BoundBy: "ou_admin2"}); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetGithubUserLink("author")
	if err != nil {
		t.Fatal(err)
	}
	if got.LarkOpenID != "ou_wang" || got.LarkName != "王五" {
		t.Fatalf("rebound = %#v", got)
	}

	if _, err := st.GetGithubUserLink("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing link error = %v, want ErrNotFound", err)
	}

	if err := st.DeleteGithubUserLink("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing error = %v, want ErrNotFound", err)
	}
	if err := st.DeleteGithubUserLink("author"); err != nil {
		t.Fatal(err)
	}
	if st.GithubUserLinkCount() != 0 {
		t.Fatalf("count after delete = %d, want 0", st.GithubUserLinkCount())
	}
}

func TestReviewFollowersSetAddList(t *testing.T) {
	st, err := Open(t.TempDir() + "/saturnus.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	thread, err := st.GetOrCreateReviewThread("oc_c", "om_1", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	req, err := st.CreateReview(ReviewRequest{
		ID:              "rvw_f",
		ThreadID:        thread.ID,
		Status:          "pending",
		PRURL:           "https://github.com/a/b/pull/1",
		Repo:            "a/b",
		PRNumber:        1,
		RequesterOpenID: "ou_zhang",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Replace semantics: the set becomes exactly these rows.
	if err := st.SetReviewFollowers(req.ID, []ReviewFollower{
		{OpenID: "ou_sender", Name: "Sender"},
		{OpenID: "ou_other", Name: "Other"},
	}); err != nil {
		t.Fatal(err)
	}
	followers := st.ListReviewFollowers(req.ID)
	if len(followers) != 2 {
		t.Fatalf("followers = %#v, want 2", followers)
	}
	seen := map[string]string{}
	for _, f := range followers {
		seen[f.OpenID] = f.Name
	}
	if seen["ou_sender"] != "Sender" || seen["ou_other"] != "Other" {
		t.Fatalf("followers = %#v, want [ou_sender(Sender), ou_other(Other)]", followers)
	}

	// Add merges, never duplicates.
	if err := st.AddReviewFollowers(req.ID, []ReviewFollower{
		{OpenID: "ou_sender", Name: "Sender"},
		{OpenID: "ou_new", Name: "New"},
	}); err != nil {
		t.Fatal(err)
	}
	followers = st.ListReviewFollowers(req.ID)
	if len(followers) != 3 {
		t.Fatalf("followers after add = %#v, want 3", followers)
	}

	// Replace drops rows not in the new set.
	if err := st.SetReviewFollowers(req.ID, []ReviewFollower{{OpenID: "ou_new", Name: "New"}}); err != nil {
		t.Fatal(err)
	}
	followers = st.ListReviewFollowers(req.ID)
	if len(followers) != 1 || followers[0].OpenID != "ou_new" {
		t.Fatalf("followers after replace = %#v, want [ou_new]", followers)
	}
}
