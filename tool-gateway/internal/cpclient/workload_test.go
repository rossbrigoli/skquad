package cpclient

// S-359 (ADR-0021 release N): workload-identity mode. The projected
// ServiceAccount token is sent as Authorization: Bearer, read fresh from
// the file on every request, and the shared internal token is never sent
// in that mode.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type seenHeaders struct {
	auth, shared string
}

type authRecorder struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen []seenHeaders
}

func newAuthRecorder(t *testing.T, h http.HandlerFunc) *authRecorder {
	t.Helper()
	rc := &authRecorder{}
	rc.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc.mu.Lock()
		rc.seen = append(rc.seen, seenHeaders{auth: r.Header.Get("Authorization"), shared: r.Header.Get(InternalTokenHeader)})
		rc.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(rc.srv.Close)
	return rc
}

func (rc *authRecorder) all() []seenHeaders {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]seenHeaders(nil), rc.seen...)
}

func writeToken(t *testing.T, dir, content string) string {
	t.Helper()
	p := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func TestSelectEndpoint(t *testing.T) {
	legacy := SelectEndpoint("http://cp", "shared", "", "")
	require.False(t, legacy.WorkloadIdentity)
	require.Equal(t, "http://cp", legacy.BaseURL)
	require.Equal(t, SharedToken("shared"), legacy.Credential)

	wi := SelectEndpoint("http://cp", "shared", "http://cp-internal:8081", "/run/token")
	require.True(t, wi.WorkloadIdentity)
	require.Equal(t, "http://cp-internal:8081", wi.BaseURL)
	require.Equal(t, ServiceAccountTokenFile("/run/token"), wi.Credential)

	// Half configurations select the legacy path (config.Load rejects
	// them before this is reached).
	require.False(t, SelectEndpoint("http://cp", "s", "http://cp-internal:8081", "").WorkloadIdentity)
	require.False(t, SelectEndpoint("http://cp", "s", "", "/run/token").WorkloadIdentity)
}

func TestWorkloadIdentitySendsBearerAndNeverSharedToken(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	tokenFile := writeToken(t, t.TempDir(), "sa-token-1\n")
	c := NewEndpointClient(SelectEndpoint("http://legacy", testToken, cp.srv.URL, tokenFile), 2*time.Second)

	get(t, c, cp.srv.URL+"/internal/v1/policy?agent=a")
	// Even a caller that set the shared header itself must not leak it.
	req, err := http.NewRequest(http.MethodGet, cp.srv.URL+"/internal/v1/credentials", nil)
	require.NoError(t, err)
	req.Header.Set(InternalTokenHeader, testToken)
	resp, err := c.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, testToken, req.Header.Get(InternalTokenHeader), "the caller's request is not mutated")

	require.Equal(t, []seenHeaders{{auth: "Bearer sa-token-1"}, {auth: "Bearer sa-token-1"}}, cp.all())
	require.Equal(t, 2*time.Second, c.Timeout)
}

func TestWorkloadIdentityRereadsRotatedToken(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	dir := t.TempDir()
	tokenFile := writeToken(t, dir, "sa-token-1")
	c := NewEndpointClient(SelectEndpoint("", "", cp.srv.URL, tokenFile), time.Second)

	get(t, c, cp.srv.URL+"/internal/v1/policy")
	// Kubelet-style rotation: atomic replace of the file.
	tmp := filepath.Join(dir, "token.new")
	require.NoError(t, os.WriteFile(tmp, []byte("sa-token-2"), 0o600))
	require.NoError(t, os.Rename(tmp, tokenFile))
	get(t, c, cp.srv.URL+"/internal/v1/policy")

	require.Equal(t, []seenHeaders{{auth: "Bearer sa-token-1"}, {auth: "Bearer sa-token-2"}}, cp.all())
}

func TestWorkloadIdentityFailsClosedWithoutToken(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	dir := t.TempDir()
	c := NewEndpointClient(SelectEndpoint("", "", cp.srv.URL, filepath.Join(dir, "missing")), time.Second)
	_, err := c.Get(cp.srv.URL + "/internal/v1/policy") //nolint:noctx // local test server
	require.Error(t, err)

	empty := writeToken(t, dir, "  \n")
	c = NewEndpointClient(SelectEndpoint("", "", cp.srv.URL, empty), time.Second)
	_, err = c.Post(cp.srv.URL+"/internal/v1/resource-usage", "application/json", strings.NewReader(`{}`)) //nolint:noctx // local test server
	require.Error(t, err)
	require.Empty(t, cp.all(), "no request reaches the CP without its credential")
}

func TestWorkloadIdentityTokenNotSentToOtherOrigin(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	other := newAuthRecorder(t, nil)
	tokenFile := writeToken(t, t.TempDir(), "sa-token-1")
	c := NewEndpointClient(SelectEndpoint("", testToken, cp.srv.URL, tokenFile), time.Second)
	get(t, c, other.srv.URL+"/internal/v1/policy")
	require.Equal(t, []seenHeaders{{}}, other.all())
	require.Empty(t, cp.all())
}

func TestWorkloadIdentityRedirectNotFollowed(t *testing.T) {
	elsewhere := newAuthRecorder(t, nil)
	cp := newAuthRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.srv.URL+"/steal", http.StatusFound)
	})
	tokenFile := writeToken(t, t.TempDir(), "sa-token-1")
	c := NewEndpointClient(SelectEndpoint("", "", cp.srv.URL, tokenFile), time.Second)
	resp := get(t, c, cp.srv.URL+"/internal/v1/policy")
	require.Equal(t, http.StatusFound, resp.StatusCode)
	require.Empty(t, elsewhere.all())
}

func TestLegacyModeUnchanged(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	c := NewEndpointClient(SelectEndpoint(cp.srv.URL, testToken, "", ""), time.Second)
	get(t, c, cp.srv.URL+"/internal/v1/policy")
	require.Equal(t, []seenHeaders{{shared: testToken}}, cp.all(), "legacy: shared token, no bearer")

	// A zero Endpoint sends nothing.
	c = NewEndpointClient(Endpoint{BaseURL: cp.srv.URL}, time.Second)
	get(t, c, cp.srv.URL+"/internal/v1/policy")
	require.Equal(t, seenHeaders{}, cp.all()[1])
}

func TestReadTokenFile(t *testing.T) {
	dir := t.TempDir()
	tok, err := ReadTokenFile(writeToken(t, dir, " abc \n"))
	require.NoError(t, err)
	require.Equal(t, "abc", tok)

	big := strings.Repeat("x", maxTokenFileBytes+1)
	_, err = ReadTokenFile(writeToken(t, dir, big))
	require.ErrorIs(t, err, errTokenFile)
	require.NotContains(t, err.Error(), big[:32])

	_, err = ReadTokenFile(dir) // a directory: open works, read fails
	require.ErrorIs(t, err, errTokenFile)
}

func TestIsIdentityRejection(t *testing.T) {
	body := func(code string) io.Reader {
		return strings.NewReader(`{"error":{"code":"` + code + `","message":"m"}}`)
	}
	for _, tc := range []struct {
		status int
		body   io.Reader
		want   bool
	}{
		{http.StatusUnauthorized, body("workload_token_missing"), true},
		{http.StatusUnauthorized, body("workload_token_invalid"), true},
		{http.StatusForbidden, body("workload_not_authorized"), true},
		{http.StatusServiceUnavailable, body("internal_auth_unavailable"), true},
		{http.StatusServiceUnavailable, body("internal_auth_unconfigured"), true},
		{http.StatusServiceUnavailable, body("workload_token_invalid"), false},
		{http.StatusOK, body("internal_auth_unavailable"), false},
		{http.StatusServiceUnavailable, nil, false},
		{http.StatusServiceUnavailable, strings.NewReader("not json"), false},
		{http.StatusServiceUnavailable, strings.NewReader(strings.Repeat(" ", maxErrorBodyBytes) + `{"error":{"code":"internal_auth_unavailable"}}`), false},
	} {
		if got := IsIdentityRejection(tc.status, tc.body); got != tc.want {
			t.Errorf("IsIdentityRejection(%d) = %v, want %v", tc.status, got, tc.want)
		}
	}
}

func TestClassifyIdentityRejection(t *testing.T) {
	body := func(code string) io.Reader {
		return strings.NewReader(`{"error":{"code":"` + code + `","message":"m"}}`)
	}
	for _, tc := range []struct {
		status int
		code   string
		want   IdentityRejection
	}{
		{http.StatusUnauthorized, "workload_token_missing", RejectedConfig},
		{http.StatusUnauthorized, "workload_token_invalid", RejectedConfig},
		{http.StatusForbidden, "workload_not_authorized", RejectedConfig},
		{http.StatusServiceUnavailable, "internal_auth_unconfigured", RejectedConfig},
		{http.StatusServiceUnavailable, "internal_auth_unavailable", RejectedTransient},
		{http.StatusServiceUnavailable, "database_unavailable", NotRejected},
		{http.StatusForbidden, "internal_auth_unavailable", NotRejected},
		{http.StatusUnauthorized, "unauthorized", NotRejected},
	} {
		if got := ClassifyIdentityRejection(tc.status, body(tc.code)); got != tc.want {
			t.Errorf("ClassifyIdentityRejection(%d, %s) = %v, want %v", tc.status, tc.code, got, tc.want)
		}
	}
}
