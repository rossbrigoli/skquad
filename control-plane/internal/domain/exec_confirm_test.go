package domain

import (
	"strings"
	"testing"
)

func TestShellQuoteMatchesShlex(t *testing.T) {
	t.Parallel()
	// Expected values are Python's shlex.quote / shlex.join.
	for _, tc := range []struct{ in, want string }{
		{"", "''"},
		{"git", "git"},
		{"./...", "./..."},
		{"a_b@c%d+e=f:g,h.i/j-k", "a_b@c%d+e=f:g,h.i/j-k"},
		{"*", "'*'"},
		{"two words", "'two words'"},
		{"it's", `'it'"'"'s'`},
		{"$HOME", "'$HOME'"},
		{"é", "'é'"},
	} {
		if got := ShellQuote(tc.in); got != tc.want {
			t.Errorf("ShellQuote(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := ShellJoin([]string{"go", "test", "./...", "-run", "X Y"}); got != "go test ./... -run 'X Y'" {
		t.Fatalf("ShellJoin = %q", got)
	}
}

func TestExecStandingTools(t *testing.T) {
	t.Parallel()
	if got := ExecStandingTools([]string{"git", "push", "origin", "main"}); len(got) != 2 ||
		got[0] != "exec=git push origin main" || got[1] != "exec*git push *" {
		t.Fatalf("tools = %q", got)
	}
	// One word: exact only; no argv0-only family.
	if got := ExecStandingTools([]string{"make"}); len(got) != 1 || got[0] != "exec=make" {
		t.Fatalf("one word = %q", got)
	}
	if _, ok := ExecStandingTool([]string{"make"}, ExecScopeFamily); ok {
		t.Fatal("family offered for a one-word argv")
	}
	if _, ok := ExecStandingTool([]string{"git", "push"}, "everything"); ok {
		t.Fatal("unknown scope accepted")
	}
	// A literal "*" argument never reads as a family scope.
	exact, _ := ExecStandingTool([]string{"git", "log", "*"}, ExecScopeExact)
	family, _ := ExecStandingTool([]string{"git", "log", "x"}, ExecScopeFamily)
	if exact == family || exact != "exec=git log '*'" || family != "exec*git log *" {
		t.Fatalf("exact %q family %q", exact, family)
	}
}

func TestValidateExecArgv(t *testing.T) {
	t.Parallel()
	ok := [][]string{{"git"}, {"go", "test", "./..."}}
	for _, argv := range ok {
		if err := ValidateExecArgv(argv); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
	many := make([]string, MaxExecConfirmArgs+1)
	for i := range many {
		many[i] = "x"
	}
	bad := [][]string{
		nil,
		{""},
		{"  "},
		{"git", "a\x00b"},
		{"git", "line\nbreak"},
		{"git", "esc\x1b[31m"},
		{"git", "c1\u0085"},
		{"git", "rtl\u202eexe.txt"},
		{"git", "zero\u200bwidth"},
		{"git", "sep\u2028x"},
		{"git", "tab\there"},
		{"git", "bad\xffutf8"},
		{"git", strings.Repeat("a", MaxExecConfirmArgBytes+1)},
		many,
		{"git", strings.Repeat("a", 1000), strings.Repeat("b", 1000), strings.Repeat("c", 1000), strings.Repeat("d", 1000), strings.Repeat("e", 100)},
	}
	for _, argv := range bad {
		if err := ValidateExecArgv(argv); err == nil {
			t.Errorf("%d words accepted", len(argv))
		}
	}
}

func TestValidateExecProgram(t *testing.T) {
	t.Parallel()
	if err := ValidateExecProgram("/usr/bin/git"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "git", "./git", "/usr/bin/\u202egit", "/tmp/a\nb", "/" + strings.Repeat("a", MaxExecProgramBytes)} {
		if ValidateExecProgram(p) == nil {
			t.Errorf("%q accepted", p)
		}
	}
	// Plain spaces and non-ASCII letters are printable.
	if err := ValidateExecArgv([]string{"git", "commit", "-m", "café fix"}); err != nil {
		t.Fatal(err)
	}
}

// The hash binds every confirmation and approval to its argv: a change to
// its encoding would orphan stored rows, so it is pinned (Sherlock's
// review, note 1).
func TestExecArgsHashVector(t *testing.T) {
	t.Parallel()
	const want = "7055ad9c88d67e6eec71a5ed537caf4eeebfcacd4a0e00b3ab65fd0329e8198d"
	if got := ExecArgsHash([]string{"git", "push", "origin", "main"}); got != want {
		t.Fatalf("ExecArgsHash = %s, want %s", got, want)
	}
}

func TestExecArgsHashAndTool(t *testing.T) {
	t.Parallel()
	a := ExecArgsHash([]string{"git", "push"})
	if a == ExecArgsHash([]string{"git push"}) || a == ExecArgsHash([]string{"git", "push", ""}) {
		t.Fatal("hash must be over the word list, not the joined text")
	}
	if len(a) != 64 {
		t.Fatalf("hash %q", a)
	}
	if got := ExecConfirmTool([]string{"/usr/bin/git", "push"}); got != "exec#git" {
		t.Fatalf("tool %q", got)
	}
}
