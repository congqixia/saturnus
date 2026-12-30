package lark

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseContactUserName(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "name", raw: `{"code":0,"data":{"user":{"name":"张三"}}}`, want: "张三"},
		{name: "en name fallback", raw: `{"code":0,"data":{"user":{"en_name":"Zhang San"}}}`, want: "Zhang San"},
		{name: "nickname fallback", raw: `{"code":0,"data":{"user":{"nickname":"zs"}}}`, want: "zs"},
		{name: "empty", raw: `{"code":0,"data":{"user":{}}}`, want: ""},
		{name: "error code", raw: `{"code":99991672,"msg":"no permission"}`, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseContactUserName([]byte(tc.raw))
			if tc.want == "" && tc.name == "error code" {
				if err == nil {
					t.Fatal("expected error for non-zero code")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseContactUsers(t *testing.T) {
	raw := []byte(`{
		"code": 0,
		"msg": "ok",
		"data": {
			"user_list": [
				{"user_id": "ou_email_user", "email": "a@example.com", "mobile": "13800000001"},
				{"open_id": "ou_name_user", "name": "Zhang San", "email": "zs@example.com"},
				{"user_id": "ou_no_contact"}
			]
		}
	}`)
	users, err := parseContactUsers(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 3 {
		t.Fatalf("got %d users, want 3", len(users))
	}
	if users[0].OpenID != "ou_email_user" {
		t.Fatalf("expected user_id fallback as open_id, got %q", users[0].OpenID)
	}
	if users[1].OpenID != "ou_name_user" || users[1].Name != "Zhang San" {
		t.Fatalf("unexpected search result: %#v", users[1])
	}
}

func TestParseContactUsersError(t *testing.T) {
	raw := []byte(`{"code": 99991672, "msg": "no permission"}`)
	if _, err := parseContactUsers(raw); err == nil {
		t.Fatal("expected error for non-zero code")
	}
}

func TestIsAllDigits(t *testing.T) {
	if !isAllDigits("13800000001") {
		t.Fatal("expected true for numeric mobile")
	}
	if isAllDigits("138-0000") {
		t.Fatal("expected false for mixed value")
	}
	if isAllDigits("") {
		t.Fatal("expected false for empty")
	}
}

func TestChatGroupDetection(t *testing.T) {
	// The list endpoint identifies groups via chat_mode ("group"/"topic"),
	// not chat_type (which is absent on list items and "private" on single
	// chats). Parse a realistic list payload and verify the filter.
	var out struct {
		Items []Chat `json:"items"`
	}
	raw := []byte(`{"items":[
		{"chat_id":"oc_a","name":"Team Milvus I","chat_mode":"group"},
		{"chat_id":"oc_b","name":"Topic Group","chat_mode":"topic"},
		{"chat_id":"oc_c","name":"Private Group","chat_mode":"private"}
	]}`)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	groups := []string{}
	for _, ch := range out.Items {
		if ch.IsGroupChat() {
			groups = append(groups, ch.ChatID)
		}
	}
	if len(groups) != 2 || groups[0] != "oc_a" || groups[1] != "oc_b" {
		t.Fatalf("groups = %v, want [oc_a oc_b]", groups)
	}
	if !out.Items[2].IsKnownNonGroup() {
		t.Fatal("expected chat_mode=private to be a known non-group")
	}
	// An empty/unknown chat_mode is treated leniently: not a known non-group.
	var unknown Chat
	if unknown.IsKnownNonGroup() {
		t.Fatal("expected unknown chat_mode to not be a known non-group")
	}
	if unknown.IsGroupChat() {
		t.Fatal("expected unknown chat_mode to not be a group")
	}
}

func TestLarkErrorDetail(t *testing.T) {
	got := larkErrorDetail([]byte(`{"code":1470400,"msg":"invalid params"}`))
	if !strings.Contains(got, "1470400") || !strings.Contains(got, "invalid params") {
		t.Fatalf("expected code+msg in error detail, got %q", got)
	}
	// Non-JSON bodies fall back to a quoted snippet.
	got = larkErrorDetail([]byte("<html>gateway error</html>"))
	if !strings.Contains(got, "gateway error") {
		t.Fatalf("expected body fallback, got %q", got)
	}
	if got := larkErrorDetail(nil); got != "" {
		t.Fatalf("expected empty detail for empty body, got %q", got)
	}
}

func TestTruncateRunes(t *testing.T) {
	if got := truncateRunes("hello", 10); got != "hello" {
		t.Fatalf("expected no truncation, got %q", got)
	}
	got := truncateRunes("你好世界", 3)
	if got != "你好世" || len([]rune(got)) != 3 {
		t.Fatalf("expected rune-safe truncation, got %q", got)
	}
}

// TestUpdateTaskBody verifies the task v2 PATCH contract: a `task` object plus
// `update_fields`, and completion expressed via `completed_at` (ms timestamp).
func TestUpdateTaskBody(t *testing.T) {
	desc := strings.Repeat("长", TaskDescriptionMaxRunes+100)
	completed := true
	payload, ok := buildTaskUpdate(UpdateTaskInput{Description: &desc, Completed: &completed})
	if !ok {
		t.Fatal("expected a payload to build")
	}
	raw, _ := json.Marshal(payload)
	if !strings.Contains(string(raw), `"update_fields"`) || !strings.Contains(string(raw), `"completed_at"`) {
		t.Fatalf("update body missing update_fields/completed_at: %s", raw)
	}
	if strings.Contains(string(raw), `"completed"`) {
		t.Fatalf("update body must not use a top-level completed field: %s", raw)
	}
	task := payload["task"].(map[string]any)
	if len([]rune(task["description"].(string))) > TaskDescriptionMaxRunes {
		t.Fatalf("description not truncated to %d runes", TaskDescriptionMaxRunes)
	}

	// Reopen: completed=false maps to completed_at "0".
	reopen := false
	payload2, _ := buildTaskUpdate(UpdateTaskInput{Completed: &reopen})
	if payload2["task"].(map[string]any)["completed_at"] != "0" {
		t.Fatalf("expected completed_at 0 for reopen, got %#v", payload2)
	}

	// No fields to update -> not ok.
	if _, ok := buildTaskUpdate(UpdateTaskInput{}); ok {
		t.Fatal("expected no payload for empty input")
	}
}

// TestCustomAttrValueShape locks the contact API's custom_attrs entry shape:
// the value is a nested object and TEXT fields carry the text in value.text.
func TestCustomAttrValueShape(t *testing.T) {
	raw := []byte(`{
		"code": 0,
		"data": {
			"user": {
				"custom_attrs": [
					{"type": "TEXT", "id": "C-github", "value": {"text": "  @octo  "}},
					{"type": "HREF", "id": "C-site", "value": {"url": "https://example.com", "text": "home"}}
				]
			}
		}
	}`)
	var out struct {
		Data struct {
			User struct {
				CustomAttrs []userCustomAttr `json:"custom_attrs"`
			} `json:"user"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data.User.CustomAttrs) != 2 {
		t.Fatalf("got %d attrs, want 2", len(out.Data.User.CustomAttrs))
	}
	if out.Data.User.CustomAttrs[0].ID != "C-github" || strings.TrimSpace(out.Data.User.CustomAttrs[0].Value.Text) != "@octo" {
		t.Fatalf("unexpected TEXT attr: %#v", out.Data.User.CustomAttrs[0])
	}
	// Non-TEXT fields carry their own fields but the same nested object; only
	// the text accessor matters for GitHub logins.
	if out.Data.User.CustomAttrs[1].ID != "C-site" || out.Data.User.CustomAttrs[1].Value.Text != "home" {
		t.Fatalf("unexpected HREF attr: %#v", out.Data.User.CustomAttrs[1])
	}
}

func TestCustomFieldDisplayName(t *testing.T) {
	mk := func(entries ...struct {
		Locale string `json:"locale"`
		Value  string `json:"value"`
	}) []struct {
		Locale string `json:"locale"`
		Value  string `json:"value"`
	} {
		return entries
	}
	if got := customFieldDisplayName(mk()); got != "" {
		t.Fatalf("expected empty for no entries, got %q", got)
	}
	if got := customFieldDisplayName(mk(struct {
		Locale string `json:"locale"`
		Value  string `json:"value"`
	}{Locale: "zh_cn", Value: "Github ID"})); got != "Github ID" {
		t.Fatalf("zh_cn fallback = %q, want Github ID", got)
	}
	// en_us wins over zh_cn.
	if got := customFieldDisplayName(mk(
		struct {
			Locale string `json:"locale"`
			Value  string `json:"value"`
		}{Locale: "zh_cn", Value: "Github ID"},
		struct {
			Locale string `json:"locale"`
			Value  string `json:"value"`
		}{Locale: "en_us", Value: "GitHub Login"},
	)); got != "GitHub Login" {
		t.Fatalf("en_us priority = %q, want GitHub Login", got)
	}
}
