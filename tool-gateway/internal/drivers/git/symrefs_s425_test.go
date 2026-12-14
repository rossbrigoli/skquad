package git

// S-425 (ADR-0025 F2c): a push to an upstream alias of a gated ref is
// held like a push to the gated ref; the lookup fails closed.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/confirmation"
)

func pendingConf() *fakeConf {
	return &fakeConf{check: &confirmation.CheckResult{Mode: "pending", ConfirmationID: "c-1"}}
}

func masterPush() string {
	return pushBody(pushCmd(sha40b, sha40c, "refs/heads/master", "report-status"))
}

func TestPushToAliasOfGatedRefIsHeld(t *testing.T) {
	conf := pendingConf()
	h := newGateHarness(t, conf)
	h.symrefs = map[string]string{"refs/heads/master": "refs/heads/main"}

	_, res, err := h.push(t, h.grant(gatedCeiling), "", masterPush())
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate)
	require.Equal(t, []string{"refs/heads/main"}, res.MatchedPatterns)
	require.Zero(t, h.hits.Load(), "nothing forwarded while held")
	require.Equal(t, int64(1), h.lsRefs.Load())
	require.Equal(t, int64(1), conf.checks.Load())
	require.Contains(t, conf.lastDisplay, "refs/heads/master is an alias of refs/heads/main upstream")
	require.Contains(t, conf.lastDisplay, "matched refs/heads/main")

	asked := *h.lsRefsBody.Load()
	require.Contains(t, asked, "command=ls-refs\n")
	require.Contains(t, asked, "symrefs\n")
	require.Contains(t, asked, "ref-prefix refs/heads/master\n")
}

func TestAliasChainIsFollowed(t *testing.T) {
	conf := pendingConf()
	h := newGateHarness(t, conf)
	h.symrefs = map[string]string{"refs/heads/master": "refs/heads/trunk", "refs/heads/trunk": "refs/heads/main"}
	// The lookup asks only for the pushed ref; a chain resolves only as
	// far as upstream answers. Ask for both by pushing both.
	body := pushBody(
		pushCmd(sha40b, sha40c, "refs/heads/master", "report-status"),
		pushCmd(sha40b, sha40c, "refs/heads/trunk", ""),
	)
	_, res, err := h.push(t, h.grant(gatedCeiling), "", body)
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate)
	require.Contains(t, conf.lastDisplay, "refs/heads/master is an alias of refs/heads/main upstream")
	require.Contains(t, conf.lastDisplay, "refs/heads/trunk is an alias of refs/heads/main upstream")
}

func TestUngatedRefWithoutAliasPasses(t *testing.T) {
	conf := pendingConf()
	h := newGateHarness(t, conf)
	h.symrefs = map[string]string{"refs/heads/master": "refs/heads/main"}

	_, res, err := h.push(t, h.grant(gatedCeiling), "", pushBody(pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status")))
	require.NoError(t, err)
	require.Equal(t, gateNone, res.Gate)
	require.Empty(t, res.Refused)
	require.Equal(t, int64(1), h.hits.Load(), "forwarded")
	require.Equal(t, int64(1), h.lsRefs.Load())
	require.Zero(t, conf.checks.Load())
}

func TestAliasLookupFailureRefusesAsTransient(t *testing.T) {
	conf := pendingConf()
	h := newGateHarness(t, conf)
	h.lsRefsFail.Store(true)

	rec, res, err := h.push(t, h.grant(gatedCeiling), "", pushBody(pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status side-band-64k")))
	require.NoError(t, err)
	require.Equal(t, gateUnavailable, res.Gate)
	require.Equal(t, "alias_check_unavailable", res.Refused)
	require.Zero(t, h.hits.Load(), "nothing forwarded")
	require.Zero(t, conf.checks.Load(), "a transient failure opens no owner approval")
	body := rec.Body.String()
	require.Contains(t, body, "skquad: alias_check_unavailable")
	require.Contains(t, body, "refs/heads/agent/x")
	require.Contains(t, body, "not a policy decision: retry the same push later")
	require.NotContains(t, body, "approval_pending")
}

func TestTooManyUnmatchedRefsAreHeldForTheOwner(t *testing.T) {
	conf := pendingConf()
	h := newGateHarness(t, conf)
	var cmds []string
	for i := 0; i <= symrefMaxPrefixes; i++ {
		caps := ""
		if i == 0 {
			caps = "report-status"
		}
		cmds = append(cmds, pushCmd(zero40, sha40, fmt.Sprintf("refs/heads/agent/%d", i), caps))
	}
	_, res, err := h.push(t, h.grant(gatedCeiling), "", pushBody(cmds...))
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate, "deterministic: held for the owner, not retried")
	require.Zero(t, h.lsRefs.Load(), "no request over the bound")
	require.Zero(t, h.hits.Load())
	require.Contains(t, conf.lastDisplay, "could not check upstream for aliases of gated branches")
}

func TestNoAliasLookupWithoutPatternsOrForDirectMatches(t *testing.T) {
	h := newGateHarness(t, pendingConf())
	h.symrefs = map[string]string{"refs/heads/master": "refs/heads/main"}

	// No push_refs_confirm in scope: no lookup, forwarded as before.
	_, _, err := h.push(t, h.grant(`{"repos_allow":["acme/*"],"allow_push":true}`), "", masterPush())
	require.NoError(t, err)
	require.Zero(t, h.lsRefs.Load())
	require.Equal(t, int64(1), h.hits.Load())

	// Every ref matches a pattern directly: held without a lookup.
	_, res, err := h.push(t, h.grant(gatedCeiling), "", mainPush("report-status"))
	require.NoError(t, err)
	require.Equal(t, gatePending, res.Gate)
	require.Zero(t, h.lsRefs.Load())
}

func TestParseLsRefs(t *testing.T) {
	answer := pkt(sha40+" HEAD symref-target:refs/heads/main\n") +
		pkt(sha40+" refs/heads/master symref-target:refs/heads/main\n") +
		pkt(sha40+" refs/heads/main\n") +
		pkt(sha40+" refs/tags/v1 peeled:"+sha40b+"\n") +
		pkt("unborn refs/heads/next symref-target:refs/heads/dev\n") + "0000"
	got, err := parseLsRefs(strings.NewReader(answer))
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		"HEAD": "refs/heads/main", "refs/heads/master": "refs/heads/main", "refs/heads/next": "refs/heads/dev",
	}, got)

	// A v0 advertisement (what a server without protocol v2 sends) or
	// garbage is an error, so the gate fails closed.
	for _, bad := range []string{
		pkt("# service=git-upload-pack\n") + "0000",
		pkt(sha40+" refs/heads/main\x00multi_ack side-band-64k\n"+"x") + "0000",
		"not pkt-lines",
		pkt(sha40 + " refs/heads/main\n"), // no flush
	} {
		_, err := parseLsRefs(strings.NewReader(bad))
		require.Error(t, err, "%q", bad)
	}

	// The answer is bounded.
	big := strings.Repeat(pkt(sha40+" refs/heads/"+strings.Repeat("x", 200)+"\n"), symrefMaxResponse/200+10) + "0000"
	_, err = parseLsRefs(strings.NewReader(big))
	require.Error(t, err)
}

func TestAliasChain(t *testing.T) {
	chain, ok, deep := aliasChain(map[string]string{"a": "b", "b": "c"}, "a")
	require.True(t, ok)
	require.False(t, deep)
	require.Equal(t, []string{"b", "c"}, chain)

	_, ok, _ = aliasChain(map[string]string{"a": "b"}, "x")
	require.False(t, ok)

	_, ok, deep = aliasChain(map[string]string{"a": "b", "b": "a"}, "a")
	require.True(t, ok)
	require.True(t, deep, "a loop fails closed")

	long := map[string]string{}
	for i := 0; i < symrefMaxDepth+2; i++ {
		long[fmt.Sprint(i)] = fmt.Sprint(i + 1)
	}
	_, _, deep = aliasChain(long, "0")
	require.True(t, deep, "a chain past the depth limit fails closed")

	// A looping alias of an ungated ref is held with every pattern.
	cmds := []pushCommand{{Ref: "refs/heads/x"}}
	lookup := func(context.Context, []string) (map[string]string, error) {
		return map[string]string{"refs/heads/x": "refs/heads/y", "refs/heads/y": "refs/heads/x"}, nil
	}
	perCmd, notes, err := gateAliases(context.Background(), lookup, []string{"refs/heads/main"}, cmds, [][]string{nil})
	require.NoError(t, err)
	require.Equal(t, [][]string{{"refs/heads/main"}}, perCmd)
	require.Contains(t, notes[0], "loops or is too long")
}

func TestGateAliasesFailsClosedWithoutLookup(t *testing.T) {
	cmds := []pushCommand{{Ref: "refs/heads/main"}, {Ref: "refs/heads/x"}}
	patterns := []string{"refs/heads/main"}
	perCmd, _ := matchConfirm(patterns, cmds)
	_, _, err := gateAliases(context.Background(), nil, patterns, cmds, perCmd)
	require.Error(t, err)

	failing := func(context.Context, []string) (map[string]string, error) { return nil, errors.New("boom") }
	perCmd, _ = matchConfirm(patterns, cmds)
	_, _, err = gateAliases(context.Background(), failing, patterns, cmds, perCmd)
	require.ErrorContains(t, err, "boom")

	// Nothing unmatched: no lookup, no error.
	perCmd, _ = matchConfirm(patterns, cmds[:1])
	_, _, err = gateAliases(context.Background(), nil, patterns, cmds[:1], perCmd)
	require.NoError(t, err)
}
