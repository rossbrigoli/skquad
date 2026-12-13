// Package cpclient builds the HTTP client every gateway component uses to
// call the control plane's internal API ({CP}/internal/v1/*: policy,
// credentials, confirmation check/consume, resource-usage).
//
// Two ways to authenticate those calls (exactly one per process):
//
//   - Legacy (S-359 PR-1c): the shared internal token
//     (SKQUAD_GATEWAY_INTERNAL_TOKEN), sent as X-Skquad-Internal-Token on
//     every request to the legacy CP URL (the public listener, :8080).
//     Without it, a source-IP check on the CP cannot tell the gateway's
//     own CP clients apart from a driver (e.g. the web driver) that an
//     agent pointed at the api-server. Deleted in ADR-0021 release N+1.
//   - Workload identity (ADR-0021 release N): when SKQUAD_CP_INTERNAL_URL
//     and SKQUAD_CP_TOKEN_FILE are both set, every request to the CP's
//     internal listener (:8081) carries "Authorization: Bearer <projected
//     ServiceAccount token>", read fresh from the file on every request
//     (the kubelet rotates it in place). The shared token is NOT sent
//     there: the internal listener never accepts it.
//
// The credential is attached by a RoundTripper, so no CP client can forget
// it, and only to requests whose scheme+host equal the configured CP base
// URL. Redirects are never followed. The credential therefore cannot
// reach any other destination even if a CP response tried to send the
// client elsewhere. Driver HTTP clients (web, rest, mcp, git, browser,
// ssh) are built separately and never use this package.
package cpclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// InternalTokenHeader carries the gateway<->CP shared internal token. The
// same header name is used in both directions (CP→gateway on
// /internal/mcp/enumerate, gateway→CP on /internal/v1/*).
const InternalTokenHeader = "X-Skquad-Internal-Token" // #nosec G101 -- HTTP header name, not a credential

// maxTokenFileBytes bounds the projected token file read (tokens are
// ~1 KiB).
const maxTokenFileBytes = 64 << 10

// Credential authenticates requests to the CP origin. The two
// implementations are SharedToken (legacy) and ServiceAccountTokenFile
// (workload identity).
type Credential interface {
	// apply sets the credential on h (a clone of the caller's request
	// headers). An error aborts the request: it is never sent without
	// its credential.
	apply(h http.Header) error
}

// SharedToken is the legacy credential: X-Skquad-Internal-Token. An empty
// token sends no header (the CP refuses such calls; the gateway logs a
// startup warning in that case).
func SharedToken(token string) Credential { return sharedToken(token) }

type sharedToken string

func (t sharedToken) apply(h http.Header) error {
	if t != "" {
		h.Set(InternalTokenHeader, string(t))
	}
	return nil
}

// ServiceAccountTokenFile is the workload-identity credential: the
// projected ServiceAccount token at path, sent as Authorization: Bearer
// and re-read on every request so kubelet rotation is picked up without
// a restart. A missing, unreadable or empty file fails the request.
func ServiceAccountTokenFile(path string) Credential { return tokenFile(path) }

type tokenFile string

// errTokenFile never includes the token.
var errTokenFile = errors.New("cpclient: projected service account token unavailable")

func (f tokenFile) apply(h http.Header) error {
	tok, err := ReadTokenFile(string(f))
	if err != nil {
		return err
	}
	// Never both: the internal listener does not accept the shared token.
	h.Del(InternalTokenHeader)
	h.Set("Authorization", "Bearer "+tok)
	return nil
}

// ReadTokenFile reads and trims a projected token file. Errors name the
// path, never the content.
func ReadTokenFile(path string) (string, error) {
	fh, err := os.Open(path) // #nosec G304 -- operator-configured projected token path
	if err != nil {
		return "", fmt.Errorf("%w: %v", errTokenFile, err)
	}
	defer fh.Close()
	buf, err := io.ReadAll(io.LimitReader(fh, maxTokenFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("%w: read %s: %v", errTokenFile, path, err)
	}
	if len(buf) > maxTokenFileBytes {
		return "", fmt.Errorf("%w: %s is larger than %d bytes", errTokenFile, path, maxTokenFileBytes)
	}
	tok := strings.TrimSpace(string(buf))
	if tok == "" {
		return "", fmt.Errorf("%w: %s is empty", errTokenFile, path)
	}
	return tok, nil
}

// Endpoint is where the gateway's CP clients send /internal/v1 calls and
// how they authenticate.
type Endpoint struct {
	BaseURL    string
	Credential Credential
	// WorkloadIdentity is true for the internal listener + projected
	// ServiceAccount token, false for the legacy URL + shared token.
	WorkloadIdentity bool
}

// IdentityRejection classifies a CP response from the internal listener
// that refuses the caller's workload identity.
type IdentityRejection int

const (
	// NotRejected: the CP accepted the identity (or this is the legacy
	// listener), whatever the status.
	NotRejected IdentityRejection = iota
	// RejectedConfig: a configuration error that will not fix itself: no
	// or an invalid projected token (401), a ServiceAccount without the
	// gateway role (403), or TokenReview not configured on the CP (503
	// internal_auth_unconfigured).
	RejectedConfig
	// RejectedTransient: the CP could not check the identity right now
	// (503 internal_auth_unavailable: TokenReview failed, timed out or was
	// rate limited). The identity may well be valid.
	RejectedTransient
)

// identityRejectionCodes are the error codes the CP's internal listener
// answers when it refuses the caller's workload identity
// (control-plane internal/httpapi/workload_auth.go), by status.
var identityRejectionCodes = map[int]map[string]IdentityRejection{
	http.StatusUnauthorized:       {"workload_token_missing": RejectedConfig, "workload_token_invalid": RejectedConfig},
	http.StatusForbidden:          {"workload_not_authorized": RejectedConfig},
	http.StatusServiceUnavailable: {"internal_auth_unavailable": RejectedTransient, "internal_auth_unconfigured": RejectedConfig},
}

// maxErrorBodyBytes bounds how much of a non-200 CP body is read to find
// its error code.
const maxErrorBodyBytes = 4 << 10

// ClassifyIdentityRejection reports whether a CP response is the internal
// listener refusing the gateway's workload identity, and whether that is
// a configuration error or transient. body is read up to 4 KiB; the
// caller still owns and closes it. The legacy listener never answers
// these codes.
func ClassifyIdentityRejection(status int, body io.Reader) IdentityRejection {
	codes := identityRejectionCodes[status]
	if codes == nil || body == nil {
		return NotRejected
	}
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(body, maxErrorBodyBytes)).Decode(&e); err != nil {
		return NotRejected
	}
	return codes[e.Error.Code]
}

// IsIdentityRejection reports whether a CP response is the internal
// listener refusing the gateway's workload identity, of either kind
// (ClassifyIdentityRejection).
func IsIdentityRejection(status int, body io.Reader) bool {
	return ClassifyIdentityRejection(status, body) != NotRejected
}

// SelectEndpoint picks the CP endpoint from the gateway config: the
// internal listener with the projected token when internalURL and
// tokenFilePath are both set, otherwise the legacy URL with the shared
// token. Config validation rejects a half configuration before this.
func SelectEndpoint(legacyURL, sharedTok, internalURL, tokenFilePath string) Endpoint {
	if internalURL != "" && tokenFilePath != "" {
		return Endpoint{BaseURL: internalURL, Credential: ServiceAccountTokenFile(tokenFilePath), WorkloadIdentity: true}
	}
	return Endpoint{BaseURL: legacyURL, Credential: SharedToken(sharedTok)}
}

// NewHTTPClient returns the client for calls to the control plane at
// cpBaseURL with the legacy shared token. timeout bounds each call.
func NewHTTPClient(cpBaseURL, token string, timeout time.Duration) *http.Client {
	return NewEndpointClient(Endpoint{BaseURL: cpBaseURL, Credential: SharedToken(token)}, timeout)
}

// NewEndpointClient returns the client for calls to ep.BaseURL carrying
// ep.Credential. timeout bounds each call.
func NewEndpointClient(ep Endpoint, timeout time.Duration) *http.Client {
	cred := ep.Credential
	if cred == nil {
		cred = SharedToken("")
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &credentialTransport{
			base:   http.DefaultTransport,
			origin: origin(ep.BaseURL),
			cred:   cred,
		},
		// The CP internal API never redirects. Following one would replay
		// the request to a location the CP response chose; return the 3xx
		// instead so the caller fails closed on the unexpected status.
		// (The origin check in credentialTransport already keeps the
		// credential off any other host; this keeps the client from going
		// there at all.)
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

type credentialTransport struct {
	base   http.RoundTripper
	origin string // "scheme://host[:port]", lower-cased; "" = never attach
	cred   Credential
}

func (t *credentialTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.origin == "" || origin(req.URL.String()) != t.origin {
		return t.base.RoundTrip(req)
	}
	// RoundTrippers must not modify the caller's request.
	r := req.Clone(req.Context())
	if err := t.cred.apply(r.Header); err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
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
