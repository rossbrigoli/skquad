// Package web implements the gateway's governed `web` driver
// (docs/tool-gateway.md §6.1, TG-3): the relocated BT-6 web_fetch.
//
// Invariants enforced here (from the policy grant's ceiling ∧ constraints
// ∧ resource config):
//
//   - GET only; ≤3 redirects with per-hop re-validation (scheme,
//     denylist, and dial-time SSRF via the shared netguard transport).
//   - Dial-time IP pin via shared netguard — defeats DNS rebinding.
//   - deny_domains / deny_cidrs: system floor (resource config) plus
//     additive tightening from ceiling and grant constraints. A grant
//     may ADD deny entries, never remove floor entries (the union is
//     what gets enforced; the CP no-escalation validator already
//     rejected grants that try to shrink denylists).
//   - max_bytes cap with truncation flag; fixed 30s timeout (mirrors
//     the BT-6 default; the web wire shape has no timeout field).
//   - rate_per_min per (agent, resource) leaky bucket.
//   - NO credential injection, ever (design §6.1: a BYO cookie on a
//     broad-web fetch + redirect = credential leak). The driver never
//     attaches auth beyond the agent's own gateway credential, which
//     never leaves the agent→gateway hop.
package web

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/shared/htmltext"
	"github.com/rossbrigoli/skquad/shared/netguard"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
)

const (
	// DefaultMaxBytes mirrors BT-6 defaultFetchMaxBytes (256 KiB).
	DefaultMaxBytes = 262144
	// DefaultTimeout mirrors BT-6 defaultFetchTimeoutSeconds. It applies
	// only when no policy layer sets timeout_seconds; the effective
	// timeout is configurable per resource/grant (see EffectivePolicy).
	DefaultTimeout = 30 * time.Second
	// MaxRedirects mirrors BT-6 fetchMaxRedirects.
	MaxRedirects = 3
	// UserAgent mirrors BT-6 fetchUserAgent for upstream parity.
	UserAgent = "skquad-webfetch/1.0"
)

// Policy is the effective web policy: ceiling ∧ constraints ∧ config.
type Policy struct {
	RatePerMin   int // 0 = unlimited
	MaxBytes     int
	Timeout      time.Duration
	AllowPrivate bool
	DenyDomains  []string
	DenyCIDRs    []*net.IPNet
}

// webShape is the shared JSON shape of web config / ceiling / constraints
// (control-plane/internal/egresspolicy package doc is the contract).
type webShape struct {
	DenyDomains    []string `json:"deny_domains"`
	DenyCIDRs      []string `json:"deny_cidrs"`
	RatePerMin     int      `json:"rate_per_min"`
	MaxBytes       int      `json:"max_bytes"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	AllowPrivate   bool     `json:"allow_private_network"`
}

func parseShape(raw json.RawMessage) (webShape, error) {
	var s webShape
	if len(raw) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("invalid web policy JSON: %w", err)
	}
	return s, nil
}

// EffectivePolicy folds resource config (system floor), the resource
// ceiling and the grant constraints into one enforced policy.
//
// Layering rules (§6.1 + §8):
//   - denylists: UNION of config ∪ ceiling ∪ constraints (additive only)
//   - numeric bounds: MIN of every layer that sets one
//   - allow_private_network: ceiling AND constraints (config mirrors the
//     ceiling; the grant can never exceed the ceiling)
func EffectivePolicy(configRaw, ceilingRaw, constraintsRaw json.RawMessage) (*Policy, error) {
	cfg, err := parseShape(configRaw)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	ce, err := parseShape(ceilingRaw)
	if err != nil {
		return nil, fmt.Errorf("ceiling: %w", err)
	}
	con, err := parseShape(constraintsRaw)
	if err != nil {
		return nil, fmt.Errorf("constraints: %w", err)
	}

	p := &Policy{MaxBytes: DefaultMaxBytes}

	layers := []webShape{cfg, ce, con}
	// Denylists: union, deduped, normalized.
	p.DenyDomains = unionDenyDomains(layers)
	if p.DenyCIDRs, err = unionDenyCIDRs(layers); err != nil {
		return nil, err
	}

	// Numeric bounds: tighten (min) across layers that set them.
	p.MaxBytes = tightest(p.MaxBytes, cfg.MaxBytes, ce.MaxBytes, con.MaxBytes)

	// Timeout: min of every layer that sets timeout_seconds; the
	// platform default applies only when no layer sets one (so an
	// admin ceiling can raise the timeout above the BT-6 default).
	timeout := tightest(0, cfg.TimeoutSeconds, ce.TimeoutSeconds, con.TimeoutSeconds)
	if timeout == 0 {
		timeout = int(DefaultTimeout / time.Second)
	}
	p.Timeout = time.Duration(timeout) * time.Second
	p.RatePerMin = tightest(0, cfg.RatePerMin, ce.RatePerMin, con.RatePerMin)

	p.AllowPrivate = ce.AllowPrivate && con.AllowPrivate
	return p, nil
}

// unionDenyDomains is every layer's deny_domains, normalized and deduped.
func unionDenyDomains(layers []webShape) []string {
	var out []string
	seen := map[string]bool{}
	for _, layer := range layers {
		for _, d := range layer.DenyDomains {
			n := netguard.NormalizeHost(d)
			if n != "" && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// unionDenyCIDRs is every layer's deny_cidrs, parsed and deduped; a
// malformed CIDR fails the whole policy.
func unionDenyCIDRs(layers []webShape) ([]*net.IPNet, error) {
	var out []*net.IPNet
	seen := map[string]bool{}
	for _, layer := range layers {
		for _, c := range layer.DenyCIDRs {
			_, n, err := net.ParseCIDR(strings.TrimSpace(c))
			if err != nil {
				return nil, fmt.Errorf("invalid deny_cidr %q", c)
			}
			if !seen[n.String()] {
				seen[n.String()] = true
				out = append(out, n)
			}
		}
	}
	return out, nil
}

// tightest is the smallest positive value among limits, or current when
// that is smaller; a current of 0 means "unset" (no limit yet).
func tightest(current int, limits ...int) int {
	for _, v := range limits {
		if v > 0 && (current == 0 || v < current) {
			current = v
		}
	}
	return current
}

// Request is the driver's inbound payload.
type Request struct {
	URL     string `json:"url"`
	Extract bool   `json:"extract,omitempty"` // html → readable text
}

// Response mirrors the CP BT-6 contract so the façade can pass it
// through unchanged; extractedText is additive (omitempty).
type Response struct {
	URL           string `json:"url"`
	Status        int    `json:"status"`
	ContentType   string `json:"contentType"`
	BodyB64       string `json:"bodyB64"`
	Truncated     bool   `json:"truncated"`
	ExtractedText string `json:"extractedText,omitempty"`
}

// Driver performs governed web fetches. It is stateless except for the
// per-(agent,resource) rate buckets.
type Driver struct {
	limits *rateLimiters
	// Resolver overrides DNS for tests (stub resolvers simulate
	// rebinding). nil uses the system resolver.
	Resolver netguard.Resolver
}

// New builds a web driver with a fresh rate-limiter state map.
func New() *Driver {
	return &Driver{limits: newRateLimiters()}
}

func (d *Driver) Name() string { return "web" }

// Handle executes one governed fetch.
func (d *Driver) Handle(ctx context.Context, req *drivers.Request) (*drivers.Response, error) {
	if req.Grant == nil {
		return nil, drivers.Denied("no_grant")
	}
	var in Request
	if err := json.Unmarshal(req.Payload, &in); err != nil {
		return nil, fmt.Errorf("bad_request: %w", err)
	}
	target := strings.TrimSpace(in.URL)
	if target == "" {
		return nil, fmt.Errorf("bad_request: url is required")
	}
	parsed, err := url.Parse(target)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("bad_request: url must be a valid http(s) URL")
	}

	pol, err := EffectivePolicy(req.Grant.Config, req.Grant.Ceiling, req.Grant.Constraints)
	if err != nil {
		// A malformed policy must never widen reach: deny.
		return nil, drivers.Denied("invalid_policy")
	}

	// Domain denylist (system floor + additive tightening).
	if netguard.DomainDenied(parsed.Hostname(), pol.DenyDomains) {
		return nil, drivers.Denied("domain_denied")
	}

	// Rate limit per (agent, resource).
	agentID := ""
	if req.Agent != nil {
		agentID = req.Agent.AgentID
	}
	if pol.RatePerMin > 0 && !d.limits.allow(agentID+"\x00"+req.Resource, pol.RatePerMin, time.Now()) {
		return nil, drivers.Denied("rate_limited")
	}

	ctx, cancel := context.WithTimeout(ctx, pol.Timeout)
	defer cancel()

	resp, err := d.get(ctx, pol, parsed)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	out, err := readResponse(resp, pol.MaxBytes, in.Extract)
	if err != nil {
		return nil, err
	}
	return &drivers.Response{StatusCode: http.StatusOK, Body: out}, nil
}

// get fetches target through the egress guard: dial-time SSRF pin and
// deny CIDRs, plus a per-hop redirect re-check against the domain
// denylist.
func (d *Driver) get(ctx context.Context, pol *Policy, target *url.URL) (*http.Response, error) {
	guard := &netguard.Guard{AllowPrivate: pol.AllowPrivate, DenyCIDRs: pol.DenyCIDRs}
	dialer := netguard.Dialer{Guard: guard, Timeout: pol.Timeout, Resolver: d.Resolver}
	client := &http.Client{
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   pol.Timeout,
			ResponseHeaderTimeout: pol.Timeout,
		},
		Timeout: pol.Timeout,
		CheckRedirect: netguard.RedirectCheck(MaxRedirects, func(host string) bool {
			return netguard.DomainDenied(host, pol.DenyDomains)
		}),
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("bad_request: invalid url")
	}
	httpReq.Header.Set("Accept", "*/*")
	httpReq.Header.Set("User-Agent", UserAgent)

	resp, err := client.Do(httpReq)
	if err != nil {
		// Classify: SSRF/denylist blocks from the guard are policy
		// denials; everything else is an upstream failure. Never echo
		// raw error text (it can carry internal host/IP detail).
		if strings.Contains(err.Error(), "ssrf_guard") || strings.Contains(err.Error(), "denied redirect") {
			return nil, drivers.Denied("ssrf_blocked")
		}
		return nil, fmt.Errorf("fetch_failed: %w", err)
	}
	return resp, nil
}

// readResponse reads at most maxBytes of the fetched body and, when
// asked and the body is HTML, its readable text.
func readResponse(resp *http.Response, maxBytes int, extract bool) (*Response, error) {
	// A surviving 3xx means the redirect cap was exhausted.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("fetch_failed: too many redirects (max %d)", MaxRedirects)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxBytes)+1))
	if err != nil {
		return nil, fmt.Errorf("fetch_failed: reading upstream: %w", err)
	}
	truncated := len(body) > maxBytes
	if truncated {
		body = body[:maxBytes]
	}

	out := &Response{
		URL:         resp.Request.URL.String(),
		Status:      resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		BodyB64:     base64.StdEncoding.EncodeToString(body),
		Truncated:   truncated,
	}
	if extract && strings.Contains(strings.ToLower(out.ContentType), "html") {
		out.ExtractedText = htmltext.Extract(string(body))
	}
	return out, nil
}

// compile-time interface check
var _ drivers.Driver = (*Driver)(nil)
