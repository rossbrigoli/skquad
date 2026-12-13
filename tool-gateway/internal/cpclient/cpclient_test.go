package cpclient

// Transport rules of the CP client (S-359): the credential goes only to
// the configured CP origin, redirects are never followed, the caller's
// request is never mutated, and the shared internal token never reaches
// the CP (release N+1).

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const testToken = "test-internal-token-FAKE" // #nosec G101 -- fake test value

func get(t *testing.T, c *http.Client, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestBearerSentToCPOnEveryRequest(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	c := NewEndpointClient(WorkloadEndpoint(cp.srv.URL, writeToken(t, t.TempDir(), "sa-token-1")), 2*time.Second)

	get(t, c, cp.srv.URL+"/internal/v1/policy?agent=a")
	get(t, c, cp.srv.URL+"/internal/v1/credentials?resource=r")
	require.Equal(t, []seenHeaders{{auth: "Bearer sa-token-1"}, {auth: "Bearer sa-token-1"}}, cp.all())
	require.Equal(t, 2*time.Second, c.Timeout)
}

func TestBearerSentWhenBaseURLHasPathOrCaseDiffers(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	// A CP base URL with a path prefix and upper-case scheme still
	// matches the origin of the requests built from it.
	c := NewEndpointClient(WorkloadEndpoint("HTTP://"+cp.srv.Listener.Addr().String()+"/cp/", writeToken(t, t.TempDir(), "sa")), time.Second)
	get(t, c, cp.srv.URL+"/cp/internal/v1/policy")
	require.Equal(t, []seenHeaders{{auth: "Bearer sa"}}, cp.all())
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	elsewhere := newAuthRecorder(t, nil)
	cp := newAuthRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.srv.URL+"/steal", http.StatusFound)
	})
	c := NewEndpointClient(WorkloadEndpoint(cp.srv.URL, writeToken(t, t.TempDir(), "sa")), time.Second)

	resp := get(t, c, cp.srv.URL+"/internal/v1/policy")
	require.Equal(t, http.StatusFound, resp.StatusCode, "the 3xx is returned to the caller, which fails closed on it")
	require.Equal(t, []seenHeaders{{auth: "Bearer sa"}}, cp.all())
	require.Empty(t, elsewhere.all(), "the redirect target must never be contacted")
}

func TestCallerRequestNotMutated(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	c := NewEndpointClient(WorkloadEndpoint(cp.srv.URL, writeToken(t, t.TempDir(), "sa")), time.Second)
	req, err := http.NewRequest(http.MethodGet, cp.srv.URL+"/internal/v1/policy", nil)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Empty(t, req.Header.Get("Authorization"))
	require.Equal(t, []seenHeaders{{auth: "Bearer sa"}}, cp.all())
}

func TestUnparseableBaseURLNeverAttaches(t *testing.T) {
	other := newAuthRecorder(t, nil)
	tokenFile := writeToken(t, t.TempDir(), "sa")
	for _, base := range []string{"", "://bad", "relative/path", "http://bad\x7fhost"} {
		c := NewEndpointClient(WorkloadEndpoint(base, tokenFile), time.Second)
		get(t, c, other.srv.URL+"/internal/v1/policy")
	}
	require.Equal(t, []seenHeaders{{}, {}, {}, {}}, other.all())
}

// TestSharedTokenNeverSentToCP: S-359 release N+1. Whatever credential
// the endpoint has (the projected token, or none), a CP request never
// carries X-Skquad-Internal-Token, even if the caller set it.
func TestSharedTokenNeverSentToCP(t *testing.T) {
	cp := newAuthRecorder(t, nil)
	for _, ep := range []Endpoint{
		WorkloadEndpoint(cp.srv.URL, writeToken(t, t.TempDir(), "sa")),
		{BaseURL: cp.srv.URL},
	} {
		c := NewEndpointClient(ep, time.Second)
		req, err := http.NewRequest(http.MethodGet, cp.srv.URL+"/internal/v1/policy", nil)
		require.NoError(t, err)
		req.Header.Set(InternalTokenHeader, testToken)
		resp, err := c.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Equal(t, testToken, req.Header.Get(InternalTokenHeader), "the caller's request is not mutated")
	}
	require.Equal(t, []seenHeaders{{auth: "Bearer sa"}, {}}, cp.all())
}

func TestOrigin(t *testing.T) {
	cases := map[string]string{
		"http://cp.svc":            "http://cp.svc",
		"HTTPS://CP.svc:8443/x?y":  "https://cp.svc:8443",
		"http://cp.svc:80/":        "http://cp.svc:80",
		"cp.svc":                   "",
		"":                         "",
		"/internal/v1/policy":      "",
		"http://[::1]:9/internal/": "http://[::1]:9",
	}
	for in, want := range cases {
		require.Equal(t, want, origin(in), in)
	}
}
