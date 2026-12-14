// ADR-0025 D1: push_refs_confirm validation and the sticky-union grant
// rule. The pattern rules mirror the gateway's confirmPatternValid
// (tool-gateway/internal/drivers/git/confirmgate.go); the sync test
// below reads the gateway's own test table so the two cannot drift.
package egresspolicy

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// confirmBadPatterns are rejected by both the control plane and the
// gateway (the gateway's TestConfirmPatternMatchAllWhenUnparseable list).
var confirmBadPatterns = []string{
	"main",             // not under refs/
	"refs/heads/a-*-*", // two stars in a segment
	"refs/**/main",     // ** not last
	"refs/heads/foo**", // ** inside a segment
	"refs/heads/a*/**", // * before a trailing **
	"refs/heads/",      // empty segment
	"refs//heads/main", // empty segment
	"refs/heads/ma in", // space
	"refs/heads/\x01",  // control character
	"refs/heads/\x7f",  // DEL
	" refs/heads/main", // leading space
	"refs/" + strings.Repeat("x", ConfirmPatternMaxLen),
	"refs/tags/v?.?.?",
	"refs/tags/v?.*",
	"refs/heads/[mr]ain",
	"refs/heads/ma\\in",
	"refs/heads/main^",
	"refs/heads/main~",
	"refs/heads/release:x",
	"refs/heads/a..b",
	"refs/heads/a@{1}",
	"refs/heads/main.",
	"refs/heads/main.lock",
	"refs/heads/.hidden",
	"refs/heads/.*",
	"",
	"heads/main",
	"/refs/heads/main",
}

// confirmGoodPatterns are accepted by both.
var confirmGoodPatterns = []string{
	"refs/heads/main",
	"refs/heads/master",
	"refs/heads/release/**",
	"refs/tags/**",
	"refs/tags/v*",
	"refs/heads/*/main",
	"refs/tags/v1.2.*",
	"refs/heads/a.b/c-d_e@f",
	"refs/heads/main.locked",
	"refs/**",
	"refs/heads/skquad/*",
	"refs/" + strings.Repeat("x", ConfirmPatternMaxLen-len("refs/")),
}

func TestConfirmPatternTable(t *testing.T) {
	for _, p := range confirmBadPatterns {
		require.False(t, ConfirmPatternValid(p), "%q must be rejected", p)
		require.NotEmpty(t, ConfirmPatternProblem(p))
	}
	for _, p := range confirmGoodPatterns {
		require.True(t, ConfirmPatternValid(p), "%q must be accepted: %s", p, ConfirmPatternProblem(p))
	}
}

func TestConfirmPatternHints(t *testing.T) {
	require.Contains(t, ConfirmPatternProblem("main"), "refs/heads/main")
	require.Contains(t, ConfirmPatternProblem("heads/main"), "refs/heads/main")
	require.Contains(t, ConfirmPatternProblem("tags/v1"), "refs/tags/v1")
	require.Contains(t, ConfirmPatternProblem("refs/heads/a*/**"), "another")
	require.Contains(t, ConfirmPatternProblem("refs/**/main"), "last segment")
}

// gatewayConfirmTest is the gateway test that holds its pattern table.
var gatewayConfirmTest = filepath.Join("..", "..", "..", "tool-gateway", "internal", "drivers", "git", "confirmgate_test.go")

// TestConfirmPatternsMatchGatewayTable parses the gateway's
// TestConfirmPatternMatchAllWhenUnparseable and checks that the control
// plane agrees on every literal pattern in it: the []string list holds
// patterns the gateway reads as unparseable (match-all), the struct
// table patterns it accepts. A pattern the CP accepts but the gateway
// cannot parse would gate every ref; one the CP rejects but the gateway
// accepts could never be stored.
func TestConfirmPatternsMatchGatewayTable(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, gatewayConfirmTest, nil, 0)
	require.NoError(t, err, "gateway confirm test file must be readable from the repo checkout")
	var fn *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "TestConfirmPatternMatchAllWhenUnparseable" {
			fn = fd
		}
	}
	require.NotNil(t, fn, "gateway test TestConfirmPatternMatchAllWhenUnparseable not found")

	var bad, good []string
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		lit, ok := rs.X.(*ast.CompositeLit)
		if !ok {
			return true
		}
		for _, el := range lit.Elts {
			switch e := el.(type) {
			case *ast.BasicLit: // []string{...}: invalid patterns
				if s, ok := stringLit(e); ok {
					bad = append(bad, s)
				}
			case *ast.CompositeLit: // struct table: {pattern, ref, want}
				if len(e.Elts) > 0 {
					if b, ok := e.Elts[0].(*ast.BasicLit); ok {
						if s, ok := stringLit(b); ok {
							good = append(good, s)
						}
					}
				}
			}
		}
		return true
	})
	require.GreaterOrEqual(t, len(bad), 20, "gateway invalid-pattern table not found or shrunk")
	require.GreaterOrEqual(t, len(good), 10, "gateway valid-pattern table not found or shrunk")
	for _, p := range bad {
		require.False(t, ConfirmPatternValid(p), "gateway treats %q as unparseable; the CP must reject it", p)
	}
	for _, p := range good {
		require.True(t, ConfirmPatternValid(p), "gateway accepts %q; the CP must too: %s", p, ConfirmPatternProblem(p))
	}
}

func stringLit(b *ast.BasicLit) (string, bool) {
	if b.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(b.Value)
	return s, err == nil
}

func TestGitCeilingPushRefsConfirm(t *testing.T) {
	ok := []string{
		`{"repos_allow":["org/*"],"push_refs_confirm":["refs/heads/main","refs/tags/**"]}`,
		`{"repos_allow":["org/*"],"push_refs_confirm":[]}`,
		`{"repos_allow":["org/*"],"push_refs_confirm":null}`,
		`{"repos_allow":["org/*"],"allow_push":true,"push_refs_allow":["refs/heads/**"],"push_refs_confirm":["refs/heads/main"]}`,
	}
	for _, c := range ok {
		require.Empty(t, ValidateCeiling("git", raw(c)), c)
	}

	v := ValidateCeiling("git", raw(`{"repos_allow":["org/*"],"push_refs_confirm":["main"]}`))
	require.Len(t, v, 1)
	require.Equal(t, "policy_ceiling.push_refs_confirm[0]", v[0].Field)
	require.Equal(t, "invalid_value", v[0].Code)
	require.Contains(t, v[0].Message, "refs/heads/main")

	v = ValidateCeiling("git", raw(`{"repos_allow":["org/*"],"push_refs_confirm":["refs/heads/main","refs/heads/a-*-*","refs/**/x"]}`))
	require.Len(t, v, 2)
	require.Equal(t, "policy_ceiling.push_refs_confirm[1]", v[0].Field)
	require.Equal(t, "policy_ceiling.push_refs_confirm[2]", v[1].Field)

	v = ValidateCeiling("git", raw(`{"repos_allow":["org/*"],"push_refs_confirm":"refs/heads/main"}`))
	require.Len(t, v, 1)
	require.Equal(t, "invalid_type", v[0].Code)

	many := make([]string, ConfirmPatternMaxCount+1)
	for i := range many {
		many[i] = "refs/heads/b" + strconv.Itoa(i)
	}
	body, _ := json.Marshal(map[string]any{"repos_allow": []string{"org/*"}, "push_refs_confirm": many})
	v = ValidateCeiling("git", body)
	require.Len(t, v, 1)
	require.Equal(t, "policy_ceiling.push_refs_confirm", v[0].Field)
	body, _ = json.Marshal(map[string]any{"repos_allow": []string{"org/*"}, "push_refs_confirm": many[:ConfirmPatternMaxCount]})
	require.Empty(t, ValidateCeiling("git", body))
}

func TestGitGrantPushRefsConfirmStickyUnion(t *testing.T) {
	gated := raw(`{"repos_allow":["org/*"],"allow_push":true,"push_refs_confirm":["refs/heads/main"]}`)
	ungated := raw(`{"repos_allow":["org/*"],"allow_push":true}`)

	// Unset, null: inherit the ceiling's gate (the gateway unions).
	require.Empty(t, ValidateGrant("git", raw(`{"allow_push":true}`), gated))
	require.Empty(t, ValidateGrant("git", raw(`{"push_refs_confirm":null}`), gated))
	// Adding patterns narrows: always allowed, with or without a ceiling list.
	require.Empty(t, ValidateGrant("git", raw(`{"push_refs_confirm":["refs/heads/main","refs/tags/**"]}`), gated))
	require.Empty(t, ValidateGrant("git", raw(`{"push_refs_confirm":["refs/tags/**"]}`), ungated))
	require.Empty(t, ValidateGrant("git", raw(`{"push_refs_confirm":[]}`), ungated))
	// A wider grant pattern keeps the ceiling's.
	require.Empty(t, ValidateGrant("git", raw(`{"push_refs_confirm":["refs/heads/*"]}`), gated))

	// A single-segment "*" does not cover a ceiling "**" (it misses
	// refs/heads/release/1); a shorter "**" prefix does.
	deep := raw(`{"repos_allow":["org/*"],"allow_push":true,"push_refs_confirm":["refs/heads/release/**"]}`)
	for _, narrower := range []string{`["refs/heads/*"]`, `["refs/heads/release/*"]`, `["refs/*/*"]`, `["refs/heads/release/*/*"]`} {
		v := ValidateGrant("git", raw(`{"push_refs_confirm":`+narrower+`}`), deep)
		require.Len(t, v, 1, narrower)
		require.Equal(t, "confirm_dropped", v[0].Code, narrower)
	}
	for _, wider := range []string{`["refs/heads/release/**"]`, `["refs/heads/**"]`, `["refs/**"]`} {
		require.Empty(t, ValidateGrant("git", raw(`{"push_refs_confirm":`+wider+`}`), deep), wider)
	}
	require.Empty(t, ValidateGrant("git", raw(`{"push_refs_confirm":["refs/heads/**"]}`), gated))

	// A list that drops a ceiling pattern is refused.
	v := ValidateGrant("git", raw(`{"push_refs_confirm":["refs/tags/**"]}`), gated)
	require.Len(t, v, 1)
	require.Equal(t, "constraints.push_refs_confirm", v[0].Field)
	require.Equal(t, "confirm_dropped", v[0].Code)
	v = ValidateGrant("git", raw(`{"push_refs_confirm":[]}`), gated)
	require.Len(t, v, 1)
	require.Equal(t, "confirm_dropped", v[0].Code)

	// A grant's patterns are validated like the ceiling's.
	v = ValidateGrant("git", raw(`{"push_refs_confirm":["refs/heads/main","main"]}`), gated)
	require.Len(t, v, 1)
	require.Equal(t, "constraints.push_refs_confirm[1]", v[0].Field)
	require.Equal(t, "invalid_value", v[0].Code)
	v = ValidateGrant("git", raw(`{"push_refs_confirm":{"x":1}}`), gated)
	require.Len(t, v, 1)
	require.Equal(t, "invalid_type", v[0].Code)

	// An invalid ceiling pattern surfaces as a ceiling violation.
	v = ValidateGrant("git", raw(`{}`), raw(`{"repos_allow":["org/*"],"push_refs_confirm":["refs/heads/a..b"]}`))
	require.Len(t, v, 1)
	require.Equal(t, "ceiling.policy_ceiling.push_refs_confirm[0]", v[0].Field)
}

func TestConfirmCovers(t *testing.T) {
	cases := []struct {
		c, ce string
		want  bool
	}{
		{"refs/heads/main", "refs/heads/main", true},
		{"refs/heads/*", "refs/heads/main", true},
		{"refs/heads/m*", "refs/heads/ma*", true},
		{"refs/heads/**", "refs/heads/*", true},
		{"refs/heads/**", "refs/heads/release/**", true},
		{"refs/**", "refs/heads/**", true},
		{"refs/heads/*", "refs/heads/**", false},
		{"refs/*/*", "refs/heads/**", false},
		{"refs/heads/release/**", "refs/heads/**", false},
		{"refs/heads/rel/**", "refs/heads/release/**", false},
		{"refs/heads/main", "refs/heads/*", false},
	}
	for _, tc := range cases {
		require.Equal(t, tc.want, confirmCovers(tc.c, tc.ce), "%s covers %s", tc.c, tc.ce)
	}
}
