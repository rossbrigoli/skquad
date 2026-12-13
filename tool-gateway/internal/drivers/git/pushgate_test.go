package git

// Tests for the S-345 push-ref gate: policy folding of
// push_refs_allow, command-section parsing (plain + gzipped bodies,
// byte-identical replay), and driver-level enforcement.

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
)

const sha40 = "1111111111111111111111111111111111111111"
const zero40 = "0000000000000000000000000000000000000000"

// pushCmd renders one receive-pack command pkt-line.
func pushCmd(old, new, ref string, caps string) string {
	s := old + " " + new + " " + ref
	if caps != "" {
		s += "\x00" + caps
	}
	return pkt(s + "\n")
}

// pushBody assembles a receive-pack body in wire order: commands, the
// flush-pkt that ends the command list, then raw (unframed) pack data.
func pushBody(cmds ...string) string {
	return strings.Join(cmds, "") + "0000" + "PACK\x00\x00\x00\x02fakepackdata"
}

func policyWith(t *testing.T, ceiling, constraints string) *Policy {
	t.Helper()
	p, err := EffectivePolicy(json.RawMessage(`{"base_url":"https://example.invalid"}`),
		json.RawMessage(ceiling), json.RawMessage(constraints))
	require.NoError(t, err)
	return p
}

// ── folding ──────────────────────────────────────────────────────────────

func TestPushRefsAllowFolding(t *testing.T) {
	// Unset everywhere = nil = unrestricted (backward compatible).
	p := policyWith(t, `{"repos_allow":["a/b"],"allow_push":true}`, `{"allow_push":true}`)
	require.Nil(t, p.PushRefsAllow)
	require.True(t, p.refAllowed("refs/heads/anything"))

	// Ceiling-only: grant inherits the ceiling list.
	p = policyWith(t, `{"repos_allow":["a/b"],"allow_push":true,"push_refs_allow":["refs/heads/agent/*"]}`, `{"allow_push":true}`)
	require.Equal(t, []string{"refs/heads/agent/*"}, p.PushRefsAllow)
	require.True(t, p.refAllowed("refs/heads/agent/x"))
	require.False(t, p.refAllowed("refs/heads/main"))

	// Grant narrows: grant list wins when set.
	p = policyWith(t, `{"push_refs_allow":["refs/heads/**"]}`, `{"push_refs_allow":["refs/heads/agent/*"]}`)
	require.Equal(t, []string{"refs/heads/agent/*"}, p.PushRefsAllow)
	require.False(t, p.refAllowed("refs/heads/main"))

	// Set-but-empty = deny every ref (explicit operator choice).
	p = policyWith(t, `{"push_refs_allow":[]}`, `{}`)
	require.NotNil(t, p.PushRefsAllow)
	require.False(t, p.refAllowed("refs/heads/agent/x"))

	// "**" covers deeper segments, "*" stays inside one segment.
	p = policyWith(t, `{"push_refs_allow":["refs/heads/agent/**","refs/tags/rel-*"]}`, `{}`)
	require.True(t, p.refAllowed("refs/heads/agent/deep/nest"))
	require.True(t, p.refAllowed("refs/tags/rel-9"))
	require.False(t, p.refAllowed("refs/tags/other"))
}

// ── command-section scanning ─────────────────────────────────────────────

func TestGateScansCommandsAndStopsAtPack(t *testing.T) {
	pol := policyWith(t, `{}`, `{}`)
	body := pushBody(
		pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status delete-refs"),
		pushCmd(sha40, zero40, "refs/heads/agent/y", ""),
	)
	gated, refs, reason := gatePushBody(strings.NewReader(body), "", pol)
	require.Equal(t, "", reason)
	require.Equal(t, []string{"refs/heads/agent/x", "refs/heads/agent/y"}, refs)
	got, _ := io.ReadAll(gated)
	require.Equal(t, body, string(got), "forwarded body must be byte-identical")
}

func TestGateDeniesRefsOutsidePolicy(t *testing.T) {
	pol := policyWith(t, `{"push_refs_allow":["refs/heads/agent/*"]}`, `{}`)
	// main sneaks in as the SECOND command — every ref is checked.
	body := pushBody(
		pushCmd(zero40, sha40, "refs/heads/agent/ok", ""),
		pushCmd(sha40, sha40, "refs/heads/main", ""),
	)
	_, refs, reason := gatePushBody(strings.NewReader(body), "", pol)
	require.Equal(t, "push_ref_denied", reason)
	require.Empty(t, refs, "denial returns no scan results — fail-closed")

	// Delete-push (new-sha all zeros) is gated like any other ref.
	_, _, reason = gatePushBody(strings.NewReader(pushBody(
		pushCmd(sha40, zero40, "refs/heads/main", ""))), "", pol)
	require.Equal(t, "push_ref_denied", reason)
}

func TestGateMalformedAndUninspectable(t *testing.T) {
	pol := policyWith(t, `{}`, `{}`)

	// Ref outside refs/ (smuggling attempt) → malformed.
	_, _, reason := gatePushBody(strings.NewReader(pushBody(
		pushCmd(zero40, sha40, "heads/main", ""))), "", pol)
	require.Equal(t, "push_body_malformed", reason)

	// Garbage gzip stream → uninspectable (fail-closed).
	_, _, reason = gatePushBody(strings.NewReader("not-gzip-at-all"), "gzip", pol)
	require.Equal(t, "push_body_uninspectable", reason)

	// Non-pkt-line body: the gate cannot read a command list, so it
	// cannot check refs. S-421: refused (was: forwarded, no refs).
	_, refs, reason := gatePushBody(strings.NewReader("fake-pack-body"), "", pol)
	require.Equal(t, "push_body_malformed", reason)
	require.Empty(t, refs)
}

func TestGateGzippedBodyReplaysByteIdentical(t *testing.T) {
	// git remote-curl gzip's every push body (S-329). The gate must
	// parse through the compression AND forward the ORIGINAL
	// compressed bytes untouched.
	pol := policyWith(t, `{"push_refs_allow":["refs/heads/agent/*"]}`, `{}`)
	plain := pushBody(pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status"))
	var comp bytes.Buffer
	zw := gzip.NewWriter(&comp)
	_, _ = zw.Write([]byte(plain))
	require.NoError(t, zw.Close())
	original := append([]byte(nil), comp.Bytes()...)

	gated, refs, reason := gatePushBody(bytes.NewReader(original), "gzip", pol)
	require.Equal(t, "", reason)
	require.Equal(t, []string{"refs/heads/agent/x"}, refs)
	forwarded, _ := io.ReadAll(gated)
	require.Equal(t, original, forwarded, "compressed bytes must survive the tee/replay untouched")

	// Denied ref through gzip.
	plainBad := pushBody(pushCmd(zero40, sha40, "refs/heads/main", ""))
	comp.Reset()
	zw = gzip.NewWriter(&comp)
	_, _ = zw.Write([]byte(plainBad))
	_ = zw.Close()
	_, _, reason = gatePushBody(bytes.NewReader(comp.Bytes()), "gzip", pol)
	require.Equal(t, "push_ref_denied", reason)
}

// ── driver-level enforcement ─────────────────────────────────────────────

func TestDriverPushRefDeniedBeforeCreds(t *testing.T) {
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer up.Close()

	creds := bearerCreds()
	d := New(creds)
	g := grantFor(
		fmt.Sprintf(`{"base_url":%q}`, up.URL),
		`{"repos_allow":["acme/*"],"allow_push":true,"push_refs_allow":["refs/heads/agent/*"]}`,
		`{"allow_push":true}`, "internal")
	req := streamReq("pusher", g, "acme/widgets.git/git-receive-pack")
	req.Payload = []byte(pushBody(pushCmd(zero40, sha40, "refs/heads/main", "")))

	rec, _, err := serve(t, d, req, http.MethodPost, "http://g/x")
	require.ErrorIs(t, err, drivers.ErrDenied)
	require.Contains(t, err.Error(), "push_ref_denied")
	require.Zero(t, hits.Load(), "denied push must never reach upstream")
	require.Zero(t, creds.calls.Load(), "denied push must not resolve credentials")
	require.Empty(t, rec.Body.String(), "nothing written before denial")
}

func TestDriverPushRefAllowedProxiedAndAudited(t *testing.T) {
	report := pkt("unpack ok\n") + pkt("ok refs/heads/agent/x\n") + "0000"
	var gotBody bytes.Buffer
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(&gotBody, r.Body)
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		_, _ = w.Write([]byte(report))
	}))
	defer up.Close()

	d := New(bearerCreds())
	g := grantFor(
		fmt.Sprintf(`{"base_url":%q}`, up.URL),
		`{"repos_allow":["acme/*"],"allow_push":true,"push_refs_allow":["refs/heads/agent/*"]}`,
		`{"allow_push":true}`, "internal")
	body := pushBody(pushCmd(zero40, sha40, "refs/heads/agent/x", "report-status"))
	req := streamReq("pusher", g, "acme/widgets.git/git-receive-pack")
	req.Payload = []byte(body)

	rec, res, err := serve(t, d, req, http.MethodPost, "http://g/x")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, report, rec.Body.String())
	require.Equal(t, body, gotBody.String(), "upstream receives the full original body")
	require.Equal(t, []string{"refs/heads/agent/x"}, res.RefsRequested)
	require.Equal(t, []string{"refs/heads/agent/x"}, res.RefsAdvanced)
}

// ── S-421: the parser fails closed ───────────────────────────────────────

const sha64 = "2222222222222222222222222222222222222222222222222222222222222222"
const zero64 = "0000000000000000000000000000000000000000000000000000000000000000"

func mainOnly(t *testing.T) *Policy {
	return policyWith(t, `{"push_refs_allow":["refs/heads/agent/*"]}`, `{}`)
}

// A push from a shallow clone sends "shallow <oid>" pkts before the
// commands. They used to end the scan with zero refs, so main got
// through push_refs_allow.
func TestGateShallowPushStillGated(t *testing.T) {
	pol := mainOnly(t)
	shallow := pkt("shallow " + sha40 + "\n")
	body := shallow + pkt("shallow "+strings.Repeat("3", 40)+"\n") + pushBody(
		pushCmd(sha40, sha40, "refs/heads/main", "report-status"))
	_, _, reason := gatePushBody(strings.NewReader(body), "", pol)
	require.Equal(t, "push_ref_denied", reason)

	ok := shallow + pushBody(pushCmd(sha40, sha40, "refs/heads/agent/x", "report-status"))
	gated, refs, reason := gatePushBody(strings.NewReader(ok), "", pol)
	require.Equal(t, "", reason)
	require.Equal(t, []string{"refs/heads/agent/x"}, refs)
	got, _ := io.ReadAll(gated)
	require.Equal(t, ok, string(got), "shallow push forwarded byte-identical")

	// shallow after a command is not in the grammar.
	_, _, reason = gatePushBody(strings.NewReader(
		pushCmd(sha40, sha40, "refs/heads/agent/x", "")+shallow+"0000"), "", pol)
	require.Equal(t, "push_body_malformed", reason)
}

func TestGateSignedPushRefused(t *testing.T) {
	pol := policyWith(t, `{}`, `{}`)
	body := pkt("push-cert\x00report-status\n") +
		pkt("certificate version 0.1\n") +
		pkt("pusher x <x@example.invalid> 0 +0000\n") +
		pkt("\n") +
		pkt(sha40+" "+sha40+" refs/heads/main\n") +
		pkt("push-cert-end\n") + "0000"
	_, refs, reason := gatePushBody(strings.NewReader(body), "", pol)
	require.Equal(t, "push_cert_unsupported", reason)
	require.Empty(t, refs)
}

func TestGateSHA256ObjectIDs(t *testing.T) {
	pol := mainOnly(t)
	_, _, reason := gatePushBody(strings.NewReader(pushBody(
		pushCmd(sha64, sha64, "refs/heads/main", "object-format=sha256"))), "", pol)
	require.Equal(t, "push_ref_denied", reason)

	_, refs, reason := gatePushBody(strings.NewReader(pkt("shallow "+sha64+"\n")+pushBody(
		pushCmd(zero64, sha64, "refs/heads/agent/x", "object-format=sha256"))), "", pol)
	require.Equal(t, "", reason)
	require.Equal(t, []string{"refs/heads/agent/x"}, refs)

	// Mixed id lengths are not a command.
	_, _, reason = gatePushBody(strings.NewReader(pushBody(
		pushCmd(sha40, sha64, "refs/heads/agent/x", ""))), "", pol)
	require.Equal(t, "push_body_malformed", reason)
}

func TestGateContentEncodings(t *testing.T) {
	pol := mainOnly(t)
	body := pushBody(pushCmd(sha40, sha40, "refs/heads/main", ""))
	for _, enc := range []string{"deflate", "br", "gzip, gzip", "x-gzip", "compress"} {
		_, _, reason := gatePushBody(strings.NewReader(body), enc, pol)
		require.Equal(t, "push_body_uninspectable", reason, enc)
	}
	for _, enc := range []string{"", "identity", " Identity "} {
		_, _, reason := gatePushBody(strings.NewReader(body), enc, pol)
		require.Equal(t, "push_ref_denied", reason, enc)
	}
	var comp bytes.Buffer
	zw := gzip.NewWriter(&comp)
	_, _ = zw.Write([]byte(body))
	require.NoError(t, zw.Close())
	_, _, reason := gatePushBody(bytes.NewReader(comp.Bytes()), "GZIP", pol)
	require.Equal(t, "push_ref_denied", reason)
}

// Anything before the flush that is not a shallow or command pkt used to
// read as "pack begins" and end the scan early, letting later refs past.
func TestGateRefusesUnreadableCommandLists(t *testing.T) {
	pol := mainOnly(t)
	main := pushCmd(sha40, sha40, "refs/heads/main", "")
	cases := map[string]string{
		"pkt before commands":      pkt("hello\n") + main + "0000",
		"empty pkt":                "0004" + main + "0000",
		"delim pkt":                "0001" + main + "0000",
		"response-end pkt":         "0002" + main + "0000",
		"length 3 (used to panic)": "0003" + main + "0000",
		"bad hex header":           "zzzz" + main + "0000",
		"no flush (EOF)":           pushCmd(sha40, sha40, "refs/heads/agent/x", ""),
		"truncated payload":        "00ff" + sha40,
		"pack pkt mid-list":        pushCmd(sha40, sha40, "refs/heads/agent/x", "") + pkt("PACKxx") + main + "0000",
		"empty body":               "",
	}
	for name, body := range cases {
		_, refs, reason := gatePushBody(strings.NewReader(body), "", pol)
		require.Equal(t, "push_body_malformed", reason, name)
		require.Empty(t, refs, name)
	}
}

// git's remote-curl sends a flush-only body to probe auth before a large
// chunked push. No commands means no ref moves; it must still pass.
func TestGateFlushOnlyProbePasses(t *testing.T) {
	pol := mainOnly(t)
	gated, refs, reason := gatePushBody(strings.NewReader("0000"), "", pol)
	require.Equal(t, "", reason)
	require.Empty(t, refs)
	got, _ := io.ReadAll(gated)
	require.Equal(t, "0000", string(got))
}
