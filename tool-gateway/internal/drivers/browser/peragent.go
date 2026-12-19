package browser

// Per-agent browser pods (S-375, docs/browser-per-agent.md §3.4 and §4).
//
// With per-agent mode on, every agent that holds a browser grant has its
// own browser-service pod, created by the operator as
// <prefix><agentId>.<namespace>. The namespace is the browser namespace,
// or with InSquadNamespace (ADR-0030) the agent's squad namespace from
// its policy snapshot. The driver:
//
//   - routes each agent to its own pod by a fully qualified name with a
//     trailing dot, so the resolver never tries search domains and an
//     NXDOMAIN window can never send the token to some other host;
//   - ignores the grant's url and never falls back to the shared Service;
//   - in squad-namespace mode, refuses the call (browser_namespace_unknown)
//     when the snapshot carries no squad namespace or one that is not a
//     DNS label, so a stale or bad answer never builds another host name;
//   - authenticates session control with a per-pod token derived from K,
//     hex(HMAC-SHA256(K, "skquad-browser-pod:v1:" + agentId)), the same
//     value the operator writes into the pod's Secret;
//   - accepts a previous K during rotation: a 401 from the current key is
//     retried once with the previous one;
//   - dials with a short connect timeout and reports a pod that is not
//     reachable (starting, scaled to zero, quota-blocked) as a retryable
//     503 browser_starting instead of a 502.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"time"
)

// BrowserTokenPrefix versions the derived token; it must match the
// operator's (operator/internal/controller/browser.go).
const BrowserTokenPrefix = "skquad-browser-pod:v1:" // #nosec G101 -- HMAC domain-separation prefix, not a credential

// MinTokenKeyLen: HMAC accepts any key, and HMAC("", ...) is computable
// by anyone who knows an agent id. Shorter keys disable per-agent mode.
const MinTokenKeyLen = 32

// PodConnectTimeout bounds the TCP connect to a per-agent pod, separate
// from the 30 s call timeout, so a cold or missing pod answers quickly.
const PodConnectTimeout = 3 * time.Second

// StartingRetryAfter is the Retry-After the caller gets with
// browser_starting.
const StartingRetryAfter = 5 * time.Second

// ReasonBrowserStarting is the 503 reason. The message the pipeline
// shows says the browser is not ready; it does not promise it is coming,
// because a quota-blocked pod looks the same from here.
const ReasonBrowserStarting = "browser_starting"

// ReasonNamespaceUnknown: squad-namespace mode, and the agent's policy
// snapshot carries no usable squad namespace.
const ReasonNamespaceUnknown = "browser_namespace_unknown"

// agentIDPattern: only a lowercase UUID may become part of a hostname.
var agentIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// dnsLabelPattern validates the namespace (an RFC 1123 label).
var dnsLabelPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// prefixPattern: a name prefix that still forms a DNS label with a UUID.
var prefixPattern = regexp.MustCompile(`^[a-z0-9][-a-z0-9]*$`)

// PerAgentConfig configures per-agent mode. Zero value = off.
type PerAgentConfig struct {
	Enabled bool
	// InSquadNamespace (ADR-0030 D1): browser pods run in each agent's
	// squad namespace, not in Namespace.
	InSquadNamespace bool
	Namespace        string
	NamePrefix       string
	Port             int
	Key              []byte // K, current
	PreviousKey      []byte // K, previous (rotation); optional
}

// Validate reports why per-agent mode cannot route. The driver then
// denies browser calls with browser_unconfigured (fail closed); it never
// falls back to the shared Service.
func (c PerAgentConfig) Validate() error {
	if !c.InSquadNamespace && !validNamespace(c.Namespace) {
		return fmt.Errorf("browser namespace %q is not a DNS label", c.Namespace)
	}
	if !prefixPattern.MatchString(c.NamePrefix) || len(c.NamePrefix)+36 > 63 {
		return fmt.Errorf("browser name prefix %q does not form a DNS label with an agent id", c.NamePrefix)
	}
	if c.Port < 1 || c.Port > 65535 {
		return fmt.Errorf("browser port %d out of range", c.Port)
	}
	if len(c.Key) < MinTokenKeyLen {
		return fmt.Errorf("browser token key missing or shorter than %d bytes", MinTokenKeyLen)
	}
	return nil
}

// validNamespace: a namespace name that may become part of a host name.
func validNamespace(ns string) bool {
	return len(ns) <= 63 && dnsLabelPattern.MatchString(ns)
}

// podNamespace is the namespace of the agent's browser pod: the browser
// namespace, or in squad-namespace mode the agent's squad namespace,
// which must be a DNS label.
func (c PerAgentConfig) podNamespace(squadNamespace string) (string, bool) {
	if !c.InSquadNamespace {
		return c.Namespace, true
	}
	return squadNamespace, validNamespace(squadNamespace)
}

// podBaseURL is the agent's own browser pod in namespace. The trailing dot
// makes the name fully qualified.
func (c PerAgentConfig) podBaseURL(agentID, namespace string) string {
	return fmt.Sprintf("http://%s%s.%s.svc.cluster.local.:%d", c.NamePrefix, agentID, namespace, c.Port)
}

// controlTokens are the tokens to try for session control, current key
// first. A previous key shorter than the minimum is ignored.
func (c PerAgentConfig) controlTokens(agentID string) []string {
	out := []string{BrowserPodToken(c.Key, agentID)}
	if len(c.PreviousKey) >= MinTokenKeyLen && !hmac.Equal(c.PreviousKey, c.Key) {
		out = append(out, BrowserPodToken(c.PreviousKey, agentID))
	}
	return out
}

// BrowserPodToken derives the per-pod control token.
func BrowserPodToken(key []byte, agentID string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(BrowserTokenPrefix + agentID))
	return hex.EncodeToString(m.Sum(nil))
}

// newPodHTTPClient dials with a short connect timeout, never uses an
// environment proxy (the token must reach the pod, nothing else), and
// never follows redirects.
func newPodHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: PodConnectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
		ResponseHeaderTimeout: Timeout,
	}
	return &http.Client{
		Timeout:   Timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// isPodUnreachable reports a failure to reach the pod at all: DNS
// failure (no Service yet), or a dial failure (no ready endpoint, the
// connect timeout, connection refused). Failures after the connection
// is made are not "starting".
func isPodUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return true
	}
	return false
}

// errUnauthorized is a 401 from session control (wrong key during K
// rotation).
var errUnauthorized = errors.New("browser_failed: session control unauthorized")

// ctxErr keeps cancellation distinct from "pod unreachable".
func ctxDone(ctx context.Context) bool { return ctx.Err() != nil }
