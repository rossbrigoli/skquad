// Package cpclient builds the HTTP client every gateway component uses to
// call the control plane's internal API ({CP}/internal/v1/*: policy,
// credentials, confirmation check/consume, resource-usage).
//
// S-359 PR-1c: the gateway authenticates those calls with the shared
// internal token (SKQUAD_GATEWAY_INTERNAL_TOKEN), sent as
// X-Skquad-Internal-Token on EVERY request. Without it, a source-IP check
// on the CP cannot tell the gateway's own CP clients apart from a driver
// (e.g. the web driver) that an agent pointed at the api-server. This is
// an interim mechanism: ADR-0021 PR-2 replaces it with a projected
// ServiceAccount token verified by TokenReview, and deletes this path.
//
// The header is attached by a RoundTripper, so no CP client can forget it,
// and only to requests whose scheme+host equal the configured CP base URL.
// Redirects are never followed. The token therefore cannot reach any
// other destination even if a CP response tried to send the client
// elsewhere. Driver HTTP clients (web, rest, mcp, git, browser, ssh) are
// built separately and never use this package.
package cpclient

import (
	"net/http"
	"net/url"
	"strings"
	"time"
)

// InternalTokenHeader carries the gateway<->CP shared internal token. The
// same header name is used in both directions (CP→gateway on
// /internal/mcp/enumerate, gateway→CP on /internal/v1/*).
const InternalTokenHeader = "X-Skquad-Internal-Token" // #nosec G101 -- HTTP header name, not a credential

// NewHTTPClient returns the client for calls to the control plane at
// cpBaseURL. timeout bounds each call. When token is non-empty every
// request to the CP origin carries InternalTokenHeader. An empty token
// sends no header (the CP refuses such calls once it enforces the token;
// the gateway logs a startup warning in that case).
func NewHTTPClient(cpBaseURL, token string, timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &tokenTransport{
			base:   http.DefaultTransport,
			origin: origin(cpBaseURL),
			token:  token,
		},
		// The CP internal API never redirects. Following one would replay
		// the request to a location the CP response chose; return the 3xx
		// instead so the caller fails closed on the unexpected status.
		// (The origin check in tokenTransport already keeps the token off
		// any other host; this keeps the client from going there at all.)
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type tokenTransport struct {
	base   http.RoundTripper
	origin string // "scheme://host[:port]", lower-cased; "" = never attach
	token  string
}

func (t *tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.token == "" || t.origin == "" || origin(req.URL.String()) != t.origin {
		return t.base.RoundTrip(req)
	}
	// RoundTrippers must not modify the caller's request.
	r := req.Clone(req.Context())
	r.Header.Set(InternalTokenHeader, t.token)
	return t.base.RoundTrip(r)
}

// origin returns the lower-cased scheme://host[:port] of raw, or "" when
// raw does not parse as an absolute URL with a host.
func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}
