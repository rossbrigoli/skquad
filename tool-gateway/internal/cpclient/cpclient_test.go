package cpclient

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const testToken = "test-internal-token-FAKE" // #nosec G101 -- fake test value

// recorder is an httptest server that records the internal-token header
// of every request it receives.
type recorder struct {
	srv *httptest.Server

	mu   sync.Mutex
	seen []string // header value per request ("" = absent)
}

func newRecorder(t *testing.T, h http.HandlerFunc) *recorder {
	t.Helper()
	rc := &recorder{}
	rc.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc.mu.Lock()
		rc.seen = append(rc.seen, r.Header.Get(InternalTokenHeader))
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

func (rc *recorder) tokens() []string {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return append([]string(nil), rc.seen...)
}

func get(t *testing.T, c *http.Client, url string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func TestTokenSentToCPOnEveryRequest(t *testing.T) {
	cp := newRecorder(t, nil)
	c := NewHTTPClient(cp.srv.URL, testToken, 2*time.Second)

	get(t, c, cp.srv.URL+"/internal/v1/policy?agent=a")
	get(t, c, cp.srv.URL+"/internal/v1/credentials?resource=r")
	require.Equal(t, []string{testToken, testToken}, cp.tokens())
	require.Equal(t, 2*time.Second, c.Timeout)
}

func TestTokenSentWhenBaseURLHasPathOrCaseDiffers(t *testing.T) {
	cp := newRecorder(t, nil)
	// A CP base URL with a path prefix and upper-case scheme still
	// matches the origin of the requests built from it.
	c := NewHTTPClient("HTTP://"+cp.srv.Listener.Addr().String()+"/cp/", testToken, time.Second)
	get(t, c, cp.srv.URL+"/cp/internal/v1/policy")
	require.Equal(t, []string{testToken}, cp.tokens())
}

func TestEmptyTokenSendsNoHeader(t *testing.T) {
	cp := newRecorder(t, nil)
	c := NewHTTPClient(cp.srv.URL, "", time.Second)
	get(t, c, cp.srv.URL+"/internal/v1/policy")
	require.Equal(t, []string{""}, cp.tokens())
}

func TestTokenNotSentToOtherOrigin(t *testing.T) {
	cp := newRecorder(t, nil)
	other := newRecorder(t, nil)
	c := NewHTTPClient(cp.srv.URL, testToken, time.Second)

	// Same client, different host:port: no header.
	get(t, c, other.srv.URL+"/internal/v1/policy")
	require.Equal(t, []string{""}, other.tokens())
	require.Empty(t, cp.tokens())
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	elsewhere := newRecorder(t, nil)
	cp := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.srv.URL+"/steal", http.StatusFound)
	})
	c := NewHTTPClient(cp.srv.URL, testToken, time.Second)

	resp := get(t, c, cp.srv.URL+"/internal/v1/policy")
	require.Equal(t, http.StatusFound, resp.StatusCode, "the 3xx is returned to the caller, which fails closed on it")
	require.Equal(t, []string{testToken}, cp.tokens())
	require.Empty(t, elsewhere.tokens(), "the redirect target must never be contacted")
}

func TestCallerRequestNotMutated(t *testing.T) {
	cp := newRecorder(t, nil)
	c := NewHTTPClient(cp.srv.URL, testToken, time.Second)
	req, err := http.NewRequest(http.MethodGet, cp.srv.URL+"/internal/v1/policy", nil)
	require.NoError(t, err)
	resp, err := c.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Empty(t, req.Header.Get(InternalTokenHeader))
	require.Equal(t, []string{testToken}, cp.tokens())
}

func TestUnparseableBaseURLNeverAttaches(t *testing.T) {
	other := newRecorder(t, nil)
	for _, base := range []string{"", "://bad", "relative/path", "http://bad\x7fhost"} {
		c := NewHTTPClient(base, testToken, time.Second)
		get(t, c, other.srv.URL+"/internal/v1/policy")
	}
	require.Equal(t, []string{"", "", "", ""}, other.tokens())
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
