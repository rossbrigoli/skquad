// Package git implements the gateway's governed `git` driver
// (docs/tool-gateway.md §6.5, TG-4b): a Git smart-HTTP proxy so an
// agent's git remote points at the gateway and the PAT never enters
// the agent pod.
//
// Invariants enforced here (effective policy = config ∧ ceiling ∧
// grant constraints, see policy.go):
//
//   - Service gating: git-upload-pack = read (clone/fetch),
//     git-receive-pack = write (push). A grant without push is
//     rejected with 403 BEFORE any credential resolution or upstream
//     connection.
//   - Repo allowlist: ceiling repos_allow (e.g. "org/repo1",
//     "org/*"), default-deny; a grant may narrow but never widen.
//     The repo is parsed from the git path; a trailing ".git" is
//     normalized away and matching is case-sensitive (GitHub-style
//     case-folding is NOT applied — allowlists stay exact).
//   - Credential injection: the per-(resource,agent) secret is
//     resolved PER CALL from the CP internal credentials API and
//     injected as Authorization (bearer PAT or basic). The agent's
//     own Authorization header is never forwarded. Secrets are never
//     logged and never appear in audit payloads.
//   - Streaming: packfile bodies pass through without full buffering
//     — io.Copy with http.Flusher chunked passthrough on both
//     directions. No io.ReadAll on request or response bodies.
//   - Cross-host redirects are refused (same credential-leak defense
//     as the rest driver).
//   - Push approval (ADR-0025, confirmgate.go): a push touching a
//     push_refs_confirm ref is held for owner approval after the
//     commands are parsed and before rate limiting, credential
//     resolution or any upstream connection, and answered in-band.
//   - Push audit: receive-pack report-status is tee-parsed
//     (streaming, reportstatus.go) so the audit names the refs the
//     push advanced/rejected.
//   - Egress: the shared netguard dial-time SSRF guard. Public by
//     default; private ranges only when the resource's grant-level
//     egress_class is "internal" (the git ceiling JSON has no egress
//     option — deviation noted in WORKLOG).
package git

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/shared/netguard"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/credentials"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
)

// Git smart-HTTP service names.
const (
	ServiceUploadPack  = "git-upload-pack"  // fetch / clone
	ServiceReceivePack = "git-receive-pack" // push
)

// Timeout bounds each upstream connection. Git transfers can be long;
// this is an idle/establish bound (the transport's per-phase
// timeouts), not a whole-stream cap — streaming a large packfile
// legitimately exceeds it between phases.
const Timeout = 120 * time.Second

// UserAgent identifies gateway-originated git traffic.
const UserAgent = "skquad-git/1.0"

// Driver performs governed git smart-HTTP proxying. State is limited
// to the per-(agent,resource) rate buckets.
type Driver struct {
	limits *rateLimiters
	creds  credentials.Resolver
	// conf answers the push_refs_confirm gate (ADR-0025). nil refuses
	// every gated push as confirmation_unavailable.
	conf ConfirmationClient
	// Resolver overrides DNS for tests (stub resolvers simulate
	// rebinding). nil uses the system resolver.
	Resolver netguard.Resolver
}

// New builds a git driver bound to a credential resolver, without a
// confirmation client: pushes to push_refs_confirm refs are refused.
func New(creds credentials.Resolver) *Driver {
	return &Driver{limits: newRateLimiters(), creds: creds}
}

// NewWithConfirmation builds a git driver that can hold pushes to
// push_refs_confirm refs for owner approval (ADR-0025).
func NewWithConfirmation(creds credentials.Resolver, conf ConfirmationClient) *Driver {
	d := New(creds)
	d.conf = conf
	return d
}

func (d *Driver) Name() string { return "git" }

// Handle is not used: the git driver is streaming-only. The pipeline
// dispatches via ServeStream (drivers.StreamingDriver).
func (d *Driver) Handle(context.Context, *drivers.Request) (*drivers.Response, error) {
	return nil, fmt.Errorf("git driver is streaming-only: use ServeStream")
}

// ServeStream proxies one git smart-HTTP exchange. req.Path carries
// the trailing path routed by the gateway
// ("<org>/<repo>.git/<service>" or "<org>/<repo>.git/info/refs"),
// and the service for info/refs comes from the query string. Nothing
// is written to w before an error is returned, except after the push
// approval gate spent an approval (pushGate.failed answers in-band).
func (d *Driver) ServeStream(w http.ResponseWriter, r *http.Request, req *drivers.Request) (*drivers.StreamResult, error) {
	if req.Grant == nil {
		return nil, drivers.Denied("no_grant")
	}
	pol, err := EffectivePolicy(req.Grant.Config, req.Grant.Ceiling, req.Grant.Constraints)
	if err != nil {
		// A malformed policy must never widen reach: deny.
		return nil, drivers.Denied("invalid_policy")
	}
	call, err := authorizeStream(r, req.Path, pol)
	if err != nil {
		return nil, err
	}

	agentID := ""
	if req.Agent != nil {
		agentID = req.Agent.AgentID
	}

	// Push approval gate (ADR-0025): after the commands are parsed,
	// before rate limiting, credential resolution and any upstream
	// connection. A refusal is answered in-band.
	var gate *pushGate
	if call.service == ServiceReceivePack && r.Method == http.MethodPost {
		gate, err = d.gatePush(r.Context(), req, pol, call, agentID)
		if err != nil {
			return nil, err
		}
		if gate != nil && gate.refusal != nil {
			return refusePush(w, call, gate), nil
		}
	}

	return d.forward(w, r, req, pol, call, gate, agentID)
}

// forward rate-limits the call, resolves the resource's credential and
// proxies the exchange upstream. A push that passed the approval gate
// keeps the gate's audit fields on every failure (gate.failed; a nil
// gate returns err).
func (d *Driver) forward(w http.ResponseWriter, r *http.Request, req *drivers.Request, pol *Policy, call *streamCall, gate *pushGate, agentID string) (*drivers.StreamResult, error) {
	if pol.RatePerMin > 0 && !d.limits.allow(agentID+"\x00"+req.Resource, pol.RatePerMin, time.Now()) {
		return gate.failed(w, call, drivers.Denied("rate_limited"))
	}

	// Per-call credential resolution (fail-closed). A git resource
	// is always credentialed: the whole point is that the PAT lives
	// at the gateway, not in the agent.
	if d.creds == nil || agentID == "" {
		return gate.failed(w, call, drivers.Denied("credentials_unavailable"))
	}
	secret, err := d.creds.Resolve(r.Context(), req.Resource, agentID)
	if err != nil {
		return gate.failed(w, call, drivers.Denied("credentials_unavailable"))
	}

	target, err := joinURL(pol.BaseURL, req.Path, r.URL.RawQuery)
	if err != nil {
		return gate.failed(w, call, fmt.Errorf("bad_request: invalid target url"))
	}
	// Egress class: public by default (no private ranges). The git
	// ceiling shape has no egress option, so the resource's
	// grant-level egress_class column is the only lever — an
	// "internal" git resource (e.g. a self-hosted Gitea on RFC1918)
	// needs it explicitly set by the admin. Deviation note vs the
	// rest driver (which folds egress from ceiling ∧ constraints
	// JSON): recorded in the WORKLOG.
	allowPrivate := strings.EqualFold(strings.TrimSpace(req.Grant.EgressClass), "internal")
	client := d.upstreamClient(target, allowPrivate)

	ctx, cancel := context.WithTimeout(r.Context(), Timeout)
	defer cancel()

	outReq, err := upstreamRequest(ctx, r, target, call.body)
	if err != nil {
		return gate.failed(w, call, err)
	}
	if err := injectAuth(outReq, secret); err != nil {
		return gate.failed(w, call, err)
	}

	resp, err := client.Do(outReq) // #nosec G704 -- governed egress by design: upstream comes from the grant-validated resource and every dial is pinned by the netguard SSRF guard
	if err != nil {
		_, derr := classifyDoError(err)
		return gate.failed(w, call, derr)
	}
	defer resp.Body.Close()

	result := &drivers.StreamResult{Repo: call.repo, Service: call.service, StatusCode: resp.StatusCode}
	result.RefsRequested = call.requestedRefs
	gate.annotate(result)
	return result, relayResponse(w, r, resp, result)
}

// refusePush answers a push the approval gate refused, in-band, and
// returns its audit record. Nothing was sent upstream.
func refusePush(w http.ResponseWriter, call *streamCall, gate *pushGate) *drivers.StreamResult {
	drainBody(w, call.body)
	caps := pushCaps(call.commands)
	f := gate.refusal
	writeReceivePackRefusal(w, call.requestedRefs, caps, f.remote, f.ng)
	result := &drivers.StreamResult{
		Repo: call.repo, Service: call.service, StatusCode: f.status,
		RefsRequested: call.requestedRefs, Refused: f.reason,
	}
	gate.annotate(result)
	return result
}

// failed handles a push the gate let through that then failed before an
// upstream answer: rate limit, credentials, target URL or the upstream
// request. A nil gate (no push_refs_confirm in scope) returns err
// alone, as before. Otherwise the result carries the gate's audit
// fields (gate, confirmation id, patterns, commands) beside err. When
// the gate spent an approval on this push (a presented confirmation id
// was consumed), git is also answered in-band, saying the approval was
// used and a new one is needed; the caller must then not write again.
func (g *pushGate) failed(w http.ResponseWriter, call *streamCall, err error) (*drivers.StreamResult, error) {
	if g == nil {
		return nil, err
	}
	result := &drivers.StreamResult{Repo: call.repo, Service: call.service, RefsRequested: call.requestedRefs}
	g.annotate(result)
	if g.confirmationID == "" || (g.gate != gateApprovedOnce && g.gate != gateStanding) {
		return result, err
	}
	// sent: the upstream request may have been delivered (an upstream
	// failure after the dial), so the outcome is not known.
	reason, sent := "git_failed", true
	var denied *drivers.DeniedError
	switch {
	case errors.As(err, &denied):
		// Refused at the gateway, or (redirect_denied) answered by
		// the forge with a redirect: no ref moved.
		reason, sent = denied.Reason, false
	case strings.HasPrefix(err.Error(), "bad_request"):
		reason, sent = "bad_request", false
	}
	outcome := "Nothing was pushed."
	if sent {
		outcome = "The push did not complete; check the remote before pushing again."
	}
	next := "Push again without the header to ask for a new approval."
	if reason == "rate_limited" {
		next = "Wait a minute, then push again without the header to ask for a new approval."
	}
	drainBody(w, call.body)
	caps := pushCaps(call.commands)
	writeReceivePackRefusal(w, call.requestedRefs, caps, []string{
		"skquad: approval " + g.confirmationID + " for " + call.repo + " was used, but the push failed (" + reason + ").",
		outcome,
		next,
	}, "skquad: "+reason+" after approval "+g.confirmationID)
	return result, err
}

// annotate copies the gate's audit fields onto result. A nil gate (no
// push_refs_confirm in scope) leaves result untouched.
func (g *pushGate) annotate(result *drivers.StreamResult) {
	if g == nil {
		return
	}
	result.Gate = g.gate
	result.ConfirmationID = g.confirmationID
	result.StandingGrantID = g.standingID
	result.MatchedPatterns = g.matched
	result.Commands = g.commands
}

// streamCall is an authorized git request: the repo and service it
// addresses and the body to send upstream.
type streamCall struct {
	repo, service string
	body          io.Reader
	requestedRefs []string
	commands      []pushCommand // receive-pack POST only
	push          *pushStream   // receive-pack POST only: body is push
}

// authorizeStream parses the git path and applies the repo allowlist,
// the push grant and the push-ref gate, all before any credential or
// network activity.
func authorizeStream(r *http.Request, path string, pol *Policy) (*streamCall, error) {
	repo, service, err := ParseGitPath(path, r.URL.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("bad_request: %v", err)
	}
	// Repo allowlist (default-deny) BEFORE any credential or network.
	if !pol.repoAllowed(repo) {
		return nil, drivers.Denied("repo_denied")
	}
	// Service gating: push requires an explicit push grant, enforced
	// before any upstream connection (read-only grants are
	// structurally incapable of pushing).
	if service == ServiceReceivePack && !pol.AllowPush {
		return nil, drivers.Denied("push_not_allowed")
	}

	// Push-ref gate (S-345): inspect the receive-pack command section
	// BEFORE credential resolution or any upstream connection — a
	// denied ref never leaves the gateway. The returned body replays
	// the inspected prefix so upstream still receives the original
	// bytes (packfile never buffered).
	call := &streamCall{repo: repo, service: service, body: streamingBody(r)}
	if service == ServiceReceivePack && r.Method == http.MethodPost {
		gated, cmds, reason := gatePushCommands(r.Body, r.Header.Get("Content-Encoding"), pol)
		if reason != "" {
			return nil, drivers.Denied(reason)
		}
		if gated != nil {
			call.body, call.push = gated, gated
		}
		call.requestedRefs = commandRefs(cmds)
		call.commands = cmds
	}
	return call, nil
}

// upstreamClient is the egress-guarded client for one git call:
// dial-time SSRF pin + per-hop redirect re-check, identical posture to
// the rest/web drivers.
func (d *Driver) upstreamClient(target string, allowPrivate bool) *http.Client {
	guard := &netguard.Guard{AllowPrivate: allowPrivate}
	dialer := netguard.Dialer{Guard: guard, Timeout: Timeout, Resolver: d.Resolver}
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		TLSHandshakeTimeout: Timeout,
		// No ResponseHeaderTimeout: git-upload-pack can hold a
		// connection while the server negotiates a large pack.
	}
	client := &http.Client{Transport: transport}
	originalHost := mustHost(target)
	// Credentials are always injected: refuse cross-host redirects
	// outright (same rule as the rest driver).
	client.CheckRedirect = func(httpReq *http.Request, via []*http.Request) error {
		if httpReq.URL.Host != originalHost {
			return fmt.Errorf("denied redirect: cross-host redirect not allowed for credentialed calls")
		}
		if len(via) >= 3 {
			return fmt.Errorf("denied redirect: too many redirects")
		}
		return nil
	}
	return client
}

// upstreamRequest builds the request to the upstream git host.
func upstreamRequest(ctx context.Context, r *http.Request, target string, body io.Reader) (*http.Request, error) {
	outReq, err := http.NewRequestWithContext(ctx, r.Method, target, body)
	if err != nil {
		return nil, fmt.Errorf("bad_request: invalid upstream request")
	}
	outReq.Header.Set("User-Agent", UserAgent)
	// Forward only the headers git needs from the client; the agent's
	// own Authorization/Cookie never rides along.
	// S-329 follow-up (2026-12-03): git's remote-curl hard-codes
	// gzip_request=1 — every git-upload-pack POST body is deflate'd and
	// labelled Content-Encoding: gzip. The body streams through
	// untouched, so the header MUST ride along or upstream (GitHub)
	// parses compressed bytes as pkt-lines and answers 400.
	// Git-Protocol is the protocol-v2 negotiation header; dropping it
	// silently downgrades sessions to v0 and desyncs a v2 client.
	for _, h := range []string{"Content-Type", "Accept", "Content-Encoding", "Git-Protocol"} {
		if v := r.Header.Get(h); v != "" {
			outReq.Header.Set(h, v)
		}
	}
	return outReq, nil
}

// relayResponse copies the upstream response through, header by header,
// minus credential-bearing headers, and records a push's ref outcome in
// result.
func relayResponse(w http.ResponseWriter, r *http.Request, resp *http.Response, result *drivers.StreamResult) error {
	copyResponseHeaders(w, resp.Header)
	w.WriteHeader(resp.StatusCode)

	flusher, _ := w.(http.Flusher)
	// The report-status tee applies ONLY to the POST push response.
	// The GET receive-pack advertisement
	// (info/refs?service=git-receive-pack) carries an early flush-pkt
	// right after the service header, per git's smart-HTTP spec; the
	// tee treats that flush as end-of-stream, which would truncate the
	// advertisement to a zero-ref stub (the "push sees 0 refs" bug).
	// Advertisements must ride the plain streaming passthrough path.
	if result.Service == ServiceReceivePack && resp.StatusCode == http.StatusOK && r.Method == http.MethodPost {
		rs, terr := teeReportStatus(resp.Body, w, flusher)
		result.RefsAdvanced = rs.Advanced
		result.RefsRejected = rs.Rejected
		if terr != nil {
			// Response bytes already streamed; report the truncation
			// as an error AFTER the audit fields are captured.
			return fmt.Errorf("git_stream: report-status parse: %w", terr)
		}
		return nil
	}
	if _, cerr := copyStream(w, resp.Body, flusher); cerr != nil {
		return fmt.Errorf("git_stream: %w", cerr)
	}
	return nil
}

// streamingBody adapts the inbound request body for the upstream
// call. GET/HEAD carry none; POST streams the raw body straight —
// never buffered whole (packfile uploads).
func streamingBody(r *http.Request) io.Reader {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return nil
	}
	if r.Body == nil {
		return nil
	}
	return r.Body
}

// copyStream pipes src to dst in fixed chunks, flushing after each
// so chunked passthrough reaches the client incrementally (no
// whole-body buffering, no head-of-line stall behind the Go writer).
func copyStream(w io.Writer, src io.Reader, flusher http.Flusher) (int64, error) {
	buf := make([]byte, 32*1024)
	var written int64
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return written, werr
			}
			flush(flusher)
			written += int64(n)
		}
		if rerr == io.EOF {
			return written, nil
		}
		if rerr != nil {
			return written, rerr
		}
	}
}

// injectAuth attaches the resolved credential. Supported kinds:
// bearer (GitHub fine-grained PAT / App installation token) and
// basic (username + token, e.g. GitHub HTTPS with any username).
//
// NOTE (live incident 2026-11-03): GitHub's git smart-HTTP endpoints
// reject `Authorization: Bearer <PAT>` with 401 "invalid credentials"
// — Bearer is a REST-API-only scheme there. Git-over-HTTPS wants the
// PAT as a *password*, so the bearer kind is sent as HTTP Basic with a
// fixed username (`x-access-token`, the GitHub convention). GitLab and
// Bitbucket also accept a PAT as a Basic password with any non-empty
// username, so this stays portable across the hosts we support.
const gitBasicUser = "x-access-token"

func injectAuth(outReq *http.Request, secret *credentials.Secret) error {
	switch secret.Kind {
	case "bearer":
		tok := secret.Fields["token"]
		if tok == "" {
			return drivers.Denied("credential_unusable")
		}
		outReq.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(gitBasicUser+":"+tok)))
	case "basic":
		user := secret.Fields["username"]
		pass := secret.Fields["password"]
		if user == "" || pass == "" {
			return drivers.Denied("credential_unusable")
		}
		outReq.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass)))
	default:
		return drivers.Denied("unsupported_auth_kind")
	}
	return nil
}

// ParseGitPath parses the routed trailing path of a git smart-HTTP
// request into (repo, service). Accepted shapes:
//
//	<org>/<repo>.git/info/refs?service=git-upload-pack
//	<org>/<repo>.git/info/refs?service=git-receive-pack
//	<org>/<repo>.git/git-upload-pack
//	<org>/<repo>.git/git-receive-pack
//
// The ".git" suffix is normalized away; matching downstream is
// case-sensitive. Nested groups (gitlab-style org/sub/repo) are
// supported: the repo is everything before the ".git" segment.
func ParseGitPath(trailing, rawQuery string) (string, string, error) {
	segs, err := gitPathSegments(trailing)
	if err != nil {
		return "", "", err
	}
	repoPath, service, err := gitService(segs, rawQuery)
	if err != nil {
		return "", "", err
	}
	if !strings.HasSuffix(repoPath, ".git") {
		return "", "", fmt.Errorf("git path must carry the .git suffix")
	}
	repo := strings.TrimSuffix(repoPath, ".git")
	if repo == "" || strings.HasSuffix(repo, "/") || !strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("git path must include org and repo")
	}
	return repo, service, nil
}

// gitPathSegments splits the trailing path, refusing empty, "." and ".."
// segments.
func gitPathSegments(trailing string) ([]string, error) {
	path := strings.Trim(trailing, "/")
	if path == "" {
		return nil, fmt.Errorf("missing git path")
	}
	segs := strings.Split(path, "/")
	for _, s := range segs {
		if s == "" || s == "." || s == ".." {
			return nil, fmt.Errorf("invalid git path")
		}
	}
	return segs, nil
}

// gitService finds the smart-HTTP service a path addresses (the info/refs
// advertisement names it in the query) and the repo path before it.
func gitService(segs []string, rawQuery string) (repoPath, service string, err error) {
	n := len(segs)
	switch {
	case n >= 4 && segs[n-2] == "info" && segs[n-1] == "refs":
		q, err := url.ParseQuery(rawQuery)
		if err != nil {
			return "", "", fmt.Errorf("invalid query")
		}
		service = q.Get("service")
		if !knownService(service) {
			return "", "", fmt.Errorf("info/refs requires service=git-upload-pack or git-receive-pack")
		}
		return strings.Join(segs[:n-2], "/"), service, nil
	case n >= 3:
		service = segs[n-1]
		if !knownService(service) {
			return "", "", fmt.Errorf("unknown git service %q", service)
		}
		return strings.Join(segs[:n-1], "/"), service, nil
	default:
		return "", "", fmt.Errorf("git path must be <org>/<repo>.git/<service>")
	}
}

// knownService reports whether service is one the proxy serves.
func knownService(service string) bool {
	return service == ServiceUploadPack || service == ServiceReceivePack
}

// joinURL appends the validated git path/query to the registered
// base_url.
func joinURL(base, path, query string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid base_url")
	}
	basePath := strings.TrimRight(u.Path, "/")
	u.Path = basePath + "/" + strings.TrimLeft(path, "/")
	u.RawQuery = query
	return u.String(), nil
}

// copyResponseHeaders passes upstream headers through minus
// credential-bearing headers (same scrub list as the rest driver).
func copyResponseHeaders(w http.ResponseWriter, h http.Header) {
	scrub := map[string]bool{
		"Set-Cookie":        true,
		"Set-Authorization": true,
		"Authorization":     true,
		"Www-Authenticate":  true,
	}
	for k, vals := range h {
		if scrub[k] || k == "Connection" {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
}

// classifyDoError maps transport errors to client-safe classes: SSRF
// guard trips are policy denials; everything else is a generic
// upstream failure. Raw error text (which can carry internal host/IP
// detail) is never echoed.
func classifyDoError(err error) (*drivers.StreamResult, error) {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "ssrf_guard"):
		return nil, drivers.Denied("ssrf_blocked")
	case strings.Contains(msg, "denied redirect"):
		return nil, drivers.Denied("redirect_denied")
	default:
		return nil, fmt.Errorf("git_failed: upstream request failed")
	}
}

func mustHost(u string) string {
	parsed, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return parsed.Host
}

// compile-time interface check
var _ drivers.StreamingDriver = (*Driver)(nil)
