package config

import "testing"

func TestGitCommitPrecedence(t *testing.T) {
	cases := []struct {
		name, chart, image, want string
	}{
		{"nothing set", "", "", "unknown"},
		{"chart default unknown, image baked", "unknown", "abc1234", "abc1234"},
		{"chart explicit wins", "def5678", "abc1234", "def5678"},
		{"image only", "", "abc1234", "abc1234"},
		{"both unknown", "unknown", "unknown", "unknown"},
		{"whitespace ignored", "  ", " abc1234 ", "abc1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SKQUAD_GIT_COMMIT", tc.chart)
			t.Setenv("SKQUAD_COMMIT", tc.image)
			if got := gitCommit(); got != tc.want {
				t.Fatalf("gitCommit() = %q, want %q", got, tc.want)
			}
		})
	}
}
