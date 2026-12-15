package domain

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEffectiveExecTier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tier, floor, want string }{
		{ExecTierLow, "", ExecTierLow},
		{ExecTierMedium, "", ExecTierMedium},
		{ExecTierLow, ExecTierMedium, ExecTierMedium},
		{ExecTierHigh, ExecTierMedium, ExecTierHigh},
		{ExecTierMedium, ExecTierHigh, ExecTierHigh},
		{"future", "", ExecTierLow},
		{"future", ExecTierHigh, ExecTierHigh},
		{ExecTierMedium, "future", ExecTierMedium},
	} {
		if got := EffectiveExecTier(tc.tier, tc.floor); got != tc.want {
			t.Errorf("EffectiveExecTier(%q, %q) = %q, want %q", tc.tier, tc.floor, got, tc.want)
		}
	}
	if ExecTierBelow(ExecTierHigh, "") || !ExecTierBelow(ExecTierLow, ExecTierMedium) || ExecTierBelow(ExecTierMedium, ExecTierMedium) {
		t.Fatal("ExecTierBelow")
	}
}

func TestCanonicalExecSettings(t *testing.T) {
	t.Parallel()
	got := CanonicalExecSettings(ExecSettings{Tier: "future", AllowedCommands: []string{" go  test * ", "", "go test *", "npm test"}})
	if got.Tier != ExecTierLow || !slices.Equal(got.AllowedCommands, []string{"go test *", "npm test"}) {
		t.Fatalf("got %+v", got)
	}
	if ExecSettingsETag(ExecSettings{Tier: ExecTierLow}) != ExecSettingsETag(DefaultExecSettings()) {
		t.Fatal("a nil list and an empty list must share an etag")
	}
}

func TestValidateExecCommandAccepts(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"git status", "go test *", "/usr/bin/make test", "npm run build", "kubectl get pods -n=default", "pytest tests/unit", "git log --oneline -5", "true"} {
		if errs, _ := ValidateExecSettings(ExecSettings{Tier: ExecTierMedium, AllowedCommands: []string{c}}); len(errs) > 0 {
			t.Errorf("%q refused: %v", c, errs)
		}
	}
}

func TestExecCommandMatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		entry string
		argv  []string
		want  bool
	}{
		{"go test", []string{"go", "test"}, true},
		{"go test", []string{"go", "test", "./..."}, false},
		{"go test", []string{"go"}, false},
		{"go test *", []string{"go", "test"}, true},
		{"go test *", []string{"go", "test", "./...", "-run", "X"}, true},
		{"go test *", []string{"go", "vet"}, false},
		{"go test *", []string{"go"}, false},
		{"git *", []string{"git"}, true},
		{"git *", []string{"git", "-c", "core.pager=sh", "log"}, true},
		{"git status", []string{"git", "status", "--porcelain"}, false},
		{"", []string{}, false},
		{"npm test", []string{}, false},
	} {
		if got := ExecCommandMatches(tc.entry, tc.argv); got != tc.want {
			t.Errorf("ExecCommandMatches(%q, %q) = %v, want %v", tc.entry, tc.argv, got, tc.want)
		}
	}
}

func TestTruncateForMessageKeepsRunes(t *testing.T) {
	t.Parallel()
	got := truncateForMessage(strings.Repeat("é", 50))
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "...") {
		t.Fatalf("got %q", got)
	}
}
