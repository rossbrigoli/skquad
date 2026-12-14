// ADR-0025 integration test: a real `git` client pushes through the
// gateway's git route to a real smart-HTTP upstream (git http-backend
// over CGI). The push_refs_confirm gate must hold a push to main
// in-band, release it on retry with the confirmation header, refuse a
// replayed approve-once id, and leave ungated branches alone.
package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/auth"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/boundary"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/confirmation"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	gitdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/git"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

// fakePushConfirm is an in-memory CP confirmation service: check opens a
// pending row, the test approves it, consume releases it once.
type fakePushConfirm struct {
	mu       sync.Mutex
	n        int
	hashes   map[string]string
	approved map[string]bool
	used     map[string]bool
	checks   []string // tool of every check
	displays []string
}

func newFakePushConfirm() *fakePushConfirm {
	return &fakePushConfirm{hashes: map[string]string{}, approved: map[string]bool{}, used: map[string]bool{}}
}

func (f *fakePushConfirm) Check(ctx context.Context, resourceID, agentID, tool, argsHash string) (*confirmation.CheckResult, error) {
	return f.CheckWithDisplay(ctx, resourceID, agentID, tool, argsHash, "")
}

func (f *fakePushConfirm) CheckWithDisplay(_ context.Context, _, _, tool, argsHash, display string) (*confirmation.CheckResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	id := fmt.Sprintf("conf-%d", f.n)
	f.hashes[id] = argsHash
	f.checks = append(f.checks, tool)
	f.displays = append(f.displays, display)
	return &confirmation.CheckResult{Mode: "pending", ConfirmationID: id}, nil
}

func (f *fakePushConfirm) Consume(_ context.Context, id, argsHash string) (*confirmation.ConsumeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.used[id]:
		return &confirmation.ConsumeResult{Reason: "denied_replayed"}, nil
	case f.hashes[id] != argsHash:
		return &confirmation.ConsumeResult{Reason: "args_hash_mismatch"}, nil
	case !f.approved[id]:
		return &confirmation.ConsumeResult{Reason: "confirmation_pending"}, nil
	}
	f.used[id] = true
	return &confirmation.ConsumeResult{Allowed: true, Mode: "once"}, nil
}

func (f *fakePushConfirm) approve(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.approved[id] = true
}

func (f *fakePushConfirm) checkCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.checks)
}

// gitUpstream serves bare repos under root through git http-backend.
// With sideband false it strips side-band capabilities from the
// receive-pack advertisement, so the client pushes without side-band.
type gitUpstream struct {
	srv          *httptest.Server
	receivePosts atomic.Int64
}

func newGitUpstream(t *testing.T, root string, sideband bool) *gitUpstream {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("git --exec-path: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend not available: %v", err)
	}
	cgiH := &cgi.Handler{
		Path: backend,
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	u := &gitUpstream{}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			u.receivePosts.Add(1)
		}
		if len(r.TransferEncoding) > 0 && r.Body != nil {
			// The gateway streams the body chunked; net/http/cgi
			// refuses that and git http-backend needs CONTENT_LENGTH.
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r.TransferEncoding = nil
		}
		if sideband || r.URL.Query().Get("service") != "git-receive-pack" {
			cgiH.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		cgiH.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(stripSideband(t, rec.Body.Bytes()))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

// stripSideband re-frames a receive-pack advertisement without the
// side-band capabilities.
func stripSideband(t *testing.T, adv []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	for len(adv) >= 4 {
		var n int
		if _, err := fmt.Sscanf(string(adv[:4]), "%04x", &n); err != nil {
			t.Fatalf("advertisement pkt header %q: %v", adv[:4], err)
		}
		if n == 0 {
			out.WriteString("0000")
			adv = adv[4:]
			continue
		}
		payload := string(adv[4:n])
		adv = adv[n:]
		if i := strings.IndexByte(payload, 0); i >= 0 {
			var caps []string
			for _, c := range strings.Fields(strings.TrimSuffix(payload[i+1:], "\n")) {
				if c != "side-band" && c != "side-band-64k" {
					caps = append(caps, c)
				}
			}
			payload = payload[:i+1] + strings.Join(caps, " ") + "\n"
		}
		out.WriteString(pktLine(payload))
	}
	return out.Bytes()
}

// gitPushEnv is a hermetic environment for the git client.
func gitPushEnv(home string) []string {
	return append(os.Environ(),
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=agent", "GIT_AUTHOR_EMAIL=agent@example.invalid",
		"GIT_COMMITTER_NAME=agent", "GIT_COMMITTER_EMAIL=agent@example.invalid",
	)
}

func runGit(t *testing.T, env []string, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func mustGit(t *testing.T, env []string, dir string, args ...string) string {
	t.Helper()
	out, err := runGit(t, env, dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(out)
}

// confirmGitHarness is a gateway with one gated git grant in front of a
// real upstream bare repo, plus a client work tree.
type confirmGitHarness struct {
	env                []string
	bare, work, remote string
	up                 *gitUpstream
	conf               *fakePushConfirm
	audit              *lockedBuffer
	creds              *gitRouteCreds
}

const confirmGitCeiling = `{"repos_allow":["acme/*"],"allow_push":true,"rate_per_min":120,"push_refs_confirm":["refs/heads/main"]}`

func newConfirmGitHarness(t *testing.T, sideband bool) *confirmGitHarness {
	t.Helper()
	return newConfirmGitHarnessWith(t, sideband, confirmGitCeiling)
}

func newConfirmGitHarnessWith(t *testing.T, sideband bool, ceiling string) *confirmGitHarness {
	t.Helper()
	return newConfirmGitHarnessGated(t, sideband, ceiling, nil)
}

// newConfirmGitHarnessGated also sets the snapshot's git_gated_repos to
// gated(upstream URL) when gated is not nil.
func newConfirmGitHarnessGated(t *testing.T, sideband bool, ceiling string, gated func(upURL string) string) *confirmGitHarness {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available")
	}
	tmp := t.TempDir()
	h := &confirmGitHarness{env: gitPushEnv(tmp), conf: newFakePushConfirm(), creds: &gitRouteCreds{}}
	root := filepath.Join(tmp, "upstream")
	h.bare = filepath.Join(root, "acme", "widgets.git")
	mustGit(t, h.env, tmp, "init", "-q", "--bare", "-b", "main", h.bare)
	mustGit(t, h.env, h.bare, "config", "http.receivepack", "true")
	h.up = newGitUpstream(t, root, sideband)

	st := newCPStub(t)
	st.set("agent-1", auth.HashCredential(testToken))
	snap := st.snapshots["agent-1"]
	grant := gitGrantJSON(h.up.srv.URL)
	grant.Ceiling = json.RawMessage(ceiling)
	snap.Grants = []policy.Grant{grant}
	if gated != nil {
		snap.GitGatedRepos = json.RawMessage(gated(h.up.srv.URL))
	}
	st.mu.Lock()
	st.snapshots["agent-1"] = snap
	st.mu.Unlock()

	pc := policy.NewClient(st.srv.URL, 30*time.Second, 2*time.Second)
	h.audit = &lockedBuffer{}
	srv := New(Deps{
		Policy:       pc,
		PolicyClient: pc,
		Boundary:     boundary.StaticVerifier{},
		Audit:        audit.NewStdoutEmitter(h.audit),
		Enabled:      func() *atomic.Bool { b := &atomic.Bool{}; b.Store(true); return b }(),
		Drivers:      map[string]drivers.Driver{},
		StreamDrivers: map[string]drivers.StreamingDriver{
			"git": gitdriver.NewWithConfirmation(h.creds, h.conf),
		},
		MaxBodyBytes: 1 << 20,
	})
	gw := httptest.NewServer(srv)
	t.Cleanup(gw.Close)
	gwURL, _ := url.Parse(gw.URL)
	gwURL.User = url.UserPassword("agent-1", testToken)
	h.remote = gwURL.String() + "/git/git-hub-1/acme/widgets.git"

	h.work = filepath.Join(tmp, "work")
	mustGit(t, h.env, tmp, "init", "-q", "-b", "main", h.work)
	// The retry hint names "origin", as an agent workspace does.
	mustGit(t, h.env, h.work, "remote", "add", "origin", h.remote)
	h.commit(t, "first")
	return h
}

// retryHint is the retry command the gateway printed on a "remote:" line.
func retryHint(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if cmd, ok := strings.CutPrefix(strings.TrimSpace(line), "remote:"); ok {
			if cmd = strings.TrimSpace(cmd); strings.HasPrefix(cmd, "git -c http.extraHeader=") {
				return cmd
			}
		}
	}
	t.Fatalf("no retry hint in:\n%s", out)
	return ""
}

// runHint runs the printed retry hint as an agent would, in a shell.
func (h *confirmGitHarness) runHint(t *testing.T, hint string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", "-c", hint)
	cmd.Dir = h.work
	cmd.Env = h.env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// lockedBuffer is an audit sink the test can read while the gateway,
// served on its own goroutines, writes to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (h *confirmGitHarness) lastAudit(t *testing.T) audit.Event {
	t.Helper()
	h.audit.mu.Lock()
	snapshot := bytes.NewBuffer(append([]byte(nil), h.audit.buf.Bytes()...))
	h.audit.mu.Unlock()
	return lastAuditEvent(t, snapshot)
}

// firstCheck is the tool and display of the first confirmation check.
func (f *fakePushConfirm) firstCheck() (string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.checks) == 0 {
		return "", ""
	}
	return f.checks[0], f.displays[0]
}

func (h *confirmGitHarness) commit(t *testing.T, msg string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.work, "f.txt"), []byte(msg+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustGit(t, h.env, h.work, "add", "f.txt")
	mustGit(t, h.env, h.work, "commit", "-q", "-m", msg)
	return mustGit(t, h.env, h.work, "rev-parse", "HEAD")
}

func (h *confirmGitHarness) push(t *testing.T, confID string, refspec string) (string, error) {
	t.Helper()
	args := []string{}
	if confID != "" {
		args = append(args, "-c", "http.extraHeader="+ConfirmationIDHeader+": "+confID)
	}
	args = append(args, "push", h.remote, refspec)
	return runGit(t, h.env, h.work, args...)
}

// upstreamRef is the upstream's sha for ref, or "" when absent.
func (h *confirmGitHarness) upstreamRef(t *testing.T, ref string) string {
	t.Helper()
	out, err := runGit(t, h.env, h.bare, "rev-parse", "--verify", "-q", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func TestGitPushConfirmRealClientSideband(t *testing.T) {
	h := newConfirmGitHarness(t, true)
	first := mustGit(t, h.env, h.work, "rev-parse", "HEAD")

	// 1. Held: non-zero exit, remote: lines, nothing upstream.
	out, err := h.push(t, "", "main")
	if err == nil {
		t.Fatalf("held push must exit non-zero:\n%s", out)
	}
	for _, want := range []string{
		"remote: skquad: push to refs/heads/main on acme/widgets needs owner approval.",
		"remote: Confirmation conf-1 was sent to the owner's inbox.",
		`remote:   git -c http.extraHeader="X-Skquad-Confirmation-Id: conf-1" push origin ` + first + `:refs/heads/main`,
		"[remote rejected] main -> main (skquad: approval_pending conf-1)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("git output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "protocol error") {
		t.Fatalf("in-band answer is not valid for git:\n%s", out)
	}
	if got := h.upstreamRef(t, "refs/heads/main"); got != "" {
		t.Fatalf("held push reached upstream: main = %s", got)
	}
	if h.up.receivePosts.Load() != 0 {
		t.Fatal("held push must not POST upstream")
	}
	tool, display := h.conf.firstCheck()
	if tool != "git_push#acme/widgets#refs/heads/main" {
		t.Fatalf("tool identity = %q", tool)
	}
	if !strings.Contains(display, "acme/widgets via \"git-hub-1\":\nmatched refs/heads/main: 1 create\ncreate refs/heads/main at "+first[:7]) {
		t.Fatalf("display = %q", display)
	}
	ev := h.lastAudit(t)
	if ev.Operation != "git_push" || ev.Decision != audit.DecisionDeny || ev.StatusCode != http.StatusAccepted ||
		!strings.Contains(ev.Detail, `"gate":"pending"`) || !strings.Contains(ev.Detail, `"confirmation_id":"conf-1"`) {
		t.Fatalf("pending audit = %+v", ev)
	}

	// 2. Retry before approval: still refused, no new request opened.
	out, err = h.push(t, "conf-1", "main")
	if err == nil || !strings.Contains(out, "skquad: confirmation_pending") {
		t.Fatalf("retry before approval must be refused (err=%v):\n%s", err, out)
	}

	// 3. Approved once: the retry, run as printed, lands.
	h.conf.approve("conf-1")
	out, err = h.runHint(t, `git -c http.extraHeader="X-Skquad-Confirmation-Id: conf-1" push origin `+first+`:refs/heads/main`)
	if err != nil {
		t.Fatalf("approved retry must pass: %v\n%s", err, out)
	}
	if got := h.upstreamRef(t, "refs/heads/main"); got != first {
		t.Fatalf("upstream main = %q want %q", got, first)
	}
	ev = h.lastAudit(t)
	if ev.Decision != audit.DecisionAllow || !strings.Contains(ev.Detail, `"gate":"approved_once"`) {
		t.Fatalf("approved audit = %+v", ev)
	}

	// 4. Replaying the approve-once id on a new commit is refused.
	h.commit(t, "second")
	out, err = h.push(t, "conf-1", "main")
	if err == nil || !strings.Contains(out, "skquad: denied_replayed") ||
		!strings.Contains(out, "remote: This confirmation was already used") {
		t.Fatalf("replayed id must be refused (err=%v):\n%s", err, out)
	}
	if got := h.upstreamRef(t, "refs/heads/main"); got != first {
		t.Fatalf("replayed push moved main to %q", got)
	}

	// 5. An ungated branch passes without any check.
	checks := h.conf.checkCount()
	out, err = h.push(t, "", "HEAD:refs/heads/agent/x")
	if err != nil {
		t.Fatalf("ungated push must pass: %v\n%s", err, out)
	}
	if h.conf.checkCount() != checks {
		t.Fatal("ungated push must not ask for approval")
	}
	if h.upstreamRef(t, "refs/heads/agent/x") == "" {
		t.Fatal("ungated push did not land")
	}
	ev = h.lastAudit(t)
	if ev.Decision != audit.DecisionAllow || !strings.Contains(ev.Detail, `"gate":"none"`) {
		t.Fatalf("ungated audit = %+v", ev)
	}
}

func TestGitPushConfirmRealClientNoSideband(t *testing.T) {
	h := newConfirmGitHarness(t, false)
	// Without side-band git has no remote: channel; the reason and the
	// id ride on the report-status line.
	out, err := h.push(t, "", "main")
	if err == nil {
		t.Fatalf("held push must exit non-zero:\n%s", out)
	}
	if !strings.Contains(out, "[remote rejected] main -> main (skquad: approval_pending conf-1)") {
		t.Fatalf("git output missing the rejection:\n%s", out)
	}
	if strings.Contains(out, "protocol error") {
		t.Fatalf("in-band answer is not valid for git:\n%s", out)
	}
	if h.up.receivePosts.Load() != 0 || h.upstreamRef(t, "refs/heads/main") != "" {
		t.Fatal("held push reached upstream")
	}

	h.conf.approve("conf-1")
	if out, err := h.push(t, "conf-1", "main"); err != nil {
		t.Fatalf("approved retry must pass: %v\n%s", err, out)
	}
	if h.upstreamRef(t, "refs/heads/main") == "" {
		t.Fatal("approved push did not land")
	}
}

func TestGitPushConfirmRetryHintRunsAsPrinted(t *testing.T) {
	// A push mixing a branch, a tag and HEAD:<ref> with no local branch
	// of that name, plus a push option. The printed hint must reproduce
	// exactly the approved command list (and options), even after the
	// agent's local main has moved on.
	h := newConfirmGitHarness(t, true)
	mustGit(t, h.env, h.bare, "config", "receive.advertisePushOptions", "true")
	approved := mustGit(t, h.env, h.work, "rev-parse", "HEAD")
	mustGit(t, h.env, h.work, "tag", "v1")

	out, err := runGit(t, h.env, h.work, "push", "-o", "ci.skip", "origin", "main", "v1", "HEAD:refs/heads/agent/z")
	if err == nil {
		t.Fatalf("held push must exit non-zero:\n%s", out)
	}
	hint := retryHint(t, out)
	want := `git -c http.extraHeader="X-Skquad-Confirmation-Id: conf-1" push origin -o ci.skip ` +
		approved + ":refs/heads/main " + approved + ":refs/tags/v1 " + approved + ":refs/heads/agent/z"
	if hint != want {
		t.Fatalf("hint = %q\nwant  %q", hint, want)
	}
	if _, display := h.conf.firstCheck(); !strings.Contains(display, `push option: "ci.skip"`) {
		t.Fatalf("display = %q", display)
	}

	// The local branch moves on before the owner decides.
	h.commit(t, "later")
	h.conf.approve("conf-1")
	out, err = h.runHint(t, hint)
	if err != nil {
		t.Fatalf("the hint, run as printed, must pass: %v\n%s", err, out)
	}
	for ref, wantSha := range map[string]string{
		"refs/heads/main": approved, "refs/tags/v1": approved, "refs/heads/agent/z": approved,
	} {
		if got := h.upstreamRef(t, ref); got != wantSha {
			t.Fatalf("upstream %s = %q want %q", ref, got, wantSha)
		}
	}
	ev := h.lastAudit(t)
	if ev.Decision != audit.DecisionAllow || !strings.Contains(ev.Detail, `"gate":"approved_once"`) {
		t.Fatalf("approved audit = %+v", ev)
	}

	// The same push without the option does not match the approval.
	later := mustGit(t, h.env, h.work, "rev-parse", "HEAD")
	out, err = runGit(t, h.env, h.work, "-c", "http.extraHeader="+ConfirmationIDHeader+": conf-1", "push", "origin", "main")
	if err == nil || h.upstreamRef(t, "refs/heads/main") == later {
		t.Fatalf("a replayed id must not move main:\n%s", out)
	}
}

func TestGitPushUngatedOptionsForwardedAsBefore(t *testing.T) {
	// No push_refs_confirm in scope: the gateway does not read the push
	// options, so pushes git receive-pack accepts (an empty -o, more
	// options than the gate's count bound, options past its capture
	// bound) reach the forge and land exactly as before the gate.
	h := newConfirmGitHarnessWith(t, true, `{"repos_allow":["acme/*"],"allow_push":true,"rate_per_min":120}`)
	mustGit(t, h.env, h.bare, "config", "receive.advertisePushOptions", "true")
	var many, big []string
	for i := 0; i < 300; i++ {
		many = append(many, "-o", fmt.Sprintf("k%d=v", i))
	}
	for i := 0; i < 40; i++ {
		big = append(big, "-o", strings.Repeat("o", 30000))
	}
	for name, opts := range map[string][]string{"empty": {"-o", ""}, "300 options": many, "over 1 MiB": big} {
		head := h.commit(t, name)
		args := append(append([]string{"push"}, opts...), "origin", "main")
		if out, err := runGit(t, h.env, h.work, args...); err != nil {
			t.Fatalf("%s: ungated push must pass: %v\n%s", name, err, out)
		}
		if got := h.upstreamRef(t, "refs/heads/main"); got != head {
			t.Fatalf("%s: upstream main = %q want %q", name, got, head)
		}
	}
	if n := h.conf.checkCount(); n != 0 {
		t.Fatalf("ungated pushes asked for %d approvals", n)
	}
}

func TestGitPushConfirmEmptyOptionIsHeldNotMalformed(t *testing.T) {
	// git push -o "" sends an empty pkt ("0004"); receive-pack takes it
	// as an empty option, so on a gated ref it is held for approval,
	// shown on the card, and the printed hint reproduces it.
	h := newConfirmGitHarness(t, true)
	mustGit(t, h.env, h.bare, "config", "receive.advertisePushOptions", "true")
	approved := mustGit(t, h.env, h.work, "rev-parse", "HEAD")
	out, err := runGit(t, h.env, h.work, "push", "-o", "", "origin", "main")
	if err == nil {
		t.Fatalf("held push must exit non-zero:\n%s", out)
	}
	hint := retryHint(t, out)
	if want := `push origin -o '' ` + approved + ":refs/heads/main"; !strings.HasSuffix(hint, want) {
		t.Fatalf("hint = %q, want suffix %q", hint, want)
	}
	if _, display := h.conf.firstCheck(); !strings.Contains(display, `push option: ""`) {
		t.Fatalf("display = %q", display)
	}
	h.conf.approve("conf-1")
	if out, err := h.runHint(t, hint); err != nil {
		t.Fatalf("the hint, run as printed, must pass: %v\n%s", err, out)
	}
	if got := h.upstreamRef(t, "refs/heads/main"); got != approved {
		t.Fatalf("upstream main = %q want %q", got, approved)
	}
}

func TestGitPushConfirmHintQuotesRefNames(t *testing.T) {
	// git allows shell metacharacters in ref names. The hint is run in
	// a shell, so a hostile ref name must reach git as a name, never
	// run as a command.
	h := newConfirmGitHarness(t, true)
	approved := mustGit(t, h.env, h.work, "rev-parse", "HEAD")
	hostile := "refs/heads/x;touch${IFS}pwned"
	out, err := runGit(t, h.env, h.work, "push", "origin", "main", "HEAD:"+hostile)
	if err == nil {
		t.Fatalf("held push must exit non-zero:\n%s", out)
	}
	hint := retryHint(t, out)
	h.conf.approve("conf-1")
	if out, err := h.runHint(t, hint); err != nil {
		t.Fatalf("the hint, run as printed, must pass: %v\n%s\n%s", err, hint, out)
	}
	if _, err := os.Stat(filepath.Join(h.work, "pwned")); err == nil {
		t.Fatalf("the hint ran a command from a ref name: %s", hint)
	}
	if got := h.upstreamRef(t, hostile); got != approved {
		t.Fatalf("upstream %s = %q want %q", hostile, got, approved)
	}
}

func TestGitPushConfirmLargeHeldPushKeepsItsAnswer(t *testing.T) {
	// A held push above the old 16 MiB drain cap: the gateway must read
	// the whole upload so that git shows the in-band answer, rather than
	// re-sending a truncated body and printing "Everything up-to-date".
	if testing.Short() {
		t.Skip("large push")
	}
	h := newConfirmGitHarness(t, true)
	big := make([]byte, 24<<20)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.work, "big.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	mustGit(t, h.env, h.work, "add", "big.bin")
	mustGit(t, h.env, h.work, "commit", "-q", "-m", "big")

	out, err := h.push(t, "", "main")
	if err == nil {
		t.Fatalf("held push must exit non-zero:\n%s", out)
	}
	if !strings.Contains(out, "[remote rejected] main -> main (skquad: approval_pending conf-1)") {
		t.Fatalf("git output missing the rejection:\n%s", out)
	}
	for _, bad := range []string{"Everything up-to-date", "RPC failed", "push_body_malformed"} {
		if strings.Contains(out, bad) {
			t.Fatalf("git output has %q:\n%s", bad, out)
		}
	}
	if h.upstreamRef(t, "refs/heads/main") != "" {
		t.Fatal("held push reached upstream")
	}
	ev := h.lastAudit(t)
	if !strings.Contains(ev.Detail, `"gate":"pending"`) {
		t.Fatalf("last audit = %+v", ev)
	}
}

func TestGitPushConfirmSpentApprovalThenRateLimited(t *testing.T) {
	// rate_per_min 2: the held push's advertisement GET takes one token
	// (the held POST none, the gate runs first), the retry's GET the
	// other, so the retry's POST is consumed and then rate limited.
	h := newConfirmGitHarnessWith(t, true,
		`{"repos_allow":["acme/*"],"allow_push":true,"rate_per_min":2,"push_refs_confirm":["refs/heads/main"]}`)
	if out, err := h.push(t, "", "main"); err == nil {
		t.Fatalf("held push must exit non-zero:\n%s", out)
	}
	h.conf.approve("conf-1")
	out, err := h.push(t, "conf-1", "main")
	if err == nil {
		t.Fatalf("rate limited push must exit non-zero:\n%s", out)
	}
	for _, want := range []string{
		"remote: skquad: approval conf-1 for acme/widgets was used, but the push failed (rate_limited).",
		"remote: Nothing was pushed.",
		"[remote rejected] main -> main (skquad: rate_limited after approval conf-1)",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("git output missing %q:\n%s", want, out)
		}
	}
	if h.upstreamRef(t, "refs/heads/main") != "" {
		t.Fatal("rate limited push reached upstream")
	}
	ev := h.lastAudit(t)
	if ev.Operation != "git_push" || ev.Decision != audit.DecisionDeny ||
		!strings.Contains(ev.Detail, `"reason":"rate_limited"`) ||
		!strings.Contains(ev.Detail, `"gate":"approved_once"`) ||
		!strings.Contains(ev.Detail, `"confirmation_id":"conf-1"`) ||
		!strings.Contains(ev.Detail, `"matched_patterns":["refs/heads/main"]`) {
		t.Fatalf("audit = %+v", ev)
	}
}

// TestGitPushConfirmGitGatedReposFromSnapshot: the agent is granted only
// an ungated resource for the repo; the CP's git_gated_repos lists the
// gate of another resource for the same repo (spelled differently), and
// a real git push to main is held with nothing sent upstream. A branch
// the list does not gate still lands.
func TestGitPushConfirmGitGatedReposFromSnapshot(t *testing.T) {
	h := newConfirmGitHarnessGated(t, true, `{"repos_allow":["acme/*"],"allow_push":true,"rate_per_min":120}`,
		func(up string) string {
			return fmt.Sprintf(`[{"base_url":%q,"repos":["Acme/Widgets.git"],"push_refs_confirm":["refs/heads/main"]}]`, up+"/")
		})
	out, err := h.push(t, "", "main")
	if err == nil || !strings.Contains(out, "skquad: approval_pending conf-1") {
		t.Fatalf("push to main must be held (err=%v):\n%s", err, out)
	}
	if h.up.receivePosts.Load() != 0 || h.upstreamRef(t, "refs/heads/main") != "" {
		t.Fatal("held push reached upstream")
	}
	if tool, _ := h.conf.firstCheck(); tool != "git_push#acme/widgets#refs/heads/main" {
		t.Fatalf("tool identity = %q", tool)
	}
	out, err = h.push(t, "", "HEAD:refs/heads/agent/x")
	if err != nil || h.upstreamRef(t, "refs/heads/agent/x") == "" {
		t.Fatalf("ungated push must land (err=%v):\n%s", err, out)
	}
}
