package review

import "testing"

func TestParseToolMajorVersion(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   int
		ok     bool
	}{
		{name: "v1 bare", output: "1.19.4\n", want: 1, ok: true},
		{name: "v1 v-prefixed", output: "v1.19.4\n", want: 1, ok: true},
		{name: "v2 bare", output: "2.2.5\n", want: 2, ok: true},
		{name: "v2 program name", output: "opencode v2.2.5\n", want: 2, ok: true},
		{name: "v2 no v", output: "opencode 2.2.5\n", want: 2, ok: true},
		{name: "v1 program name dash", output: "opencode-ai 1.19.4\n", want: 1, ok: true},
		{name: "empty", output: "", want: 0, ok: false},
		{name: "garbage", output: "not a version\n", want: 0, ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseToolMajorVersion(tc.output)
			if tc.ok {
				if err != nil {
					t.Fatalf("parseToolMajorVersion(%q) = error %v", tc.output, err)
				}
				if got != tc.want {
					t.Fatalf("parseToolMajorVersion(%q) = %d, want %d", tc.output, got, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("parseToolMajorVersion(%q) = %d, want error", tc.output, got)
			}
		})
	}
}
