package httpapi

// S-359 PR-1c: the gateway sends the gateway<->CP internal token on its own
// CP calls, and NEVER on driver traffic. The second property is what
// stops an agent from making the gateway's web driver fetch the CP's
// /internal/v1 API with the gateway's authority: the request reaches the
// CP (it comes from a gateway pod), but without the token, so a CP that
// enforces the token refuses it.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/auth"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/boundary"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/credentials"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	restdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/rest"
	webdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/web"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

const testInternalToken = "internal-token-FAKE" // #nosec G101 -- fake test value

// headerRecorder is an upstream that records the internal-token header
// (and presence) of every request it receives.
type headerRecorder struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen []http.Header
}

func newHeaderRecorder(t *testing.T) *headerRecorder {
	t.Helper()
	hr := &headerRecorder{}
	hr.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hr.mu.Lock()
		hr.seen = append(hr.seen, r.Header.Clone())
		hr.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(hr.srv.Close)
	return hr
}

func (hr *headerRecorder) headers() []http.Header {
	hr.mu.Lock()
	defer hr.mu.Unlock()
	return append([]http.Header(nil), hr.seen...)
}

func (st *cpStub) seenRequests() []cpSeen {
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]cpSeen(nil), st.seen...)
}

func newTokenedWebServer(t *testing.T, st *cpStub) *Server {
	t.Helper()
	pc := policy.NewClient(st.srv.URL, time.Hour, 2*time.Second, testInternalToken)
	return New(Deps{
		Policy:        pc,
		PolicyClient:  pc,
		Boundary:      boundary.StaticVerifier{},
		Audit:         audit.NewStdoutEmitter(&bytes.Buffer{}),
		Enabled:       func() *atomic.Bool { b := &atomic.Bool{}; b.Store(true); return b }(),
		Drivers:       map[string]drivers.Driver{"web": webdriver.New()},
		InternalToken: testInternalToken,
	})
}

func TestWebDriverUpstreamNeverGetsInternalToken(t *testing.T) {
	up := newHeaderRecorder(t)
	st := newCPStub(t)
	st.setWebGrant("agent-1", auth.HashCredential(testToken), `{}`,
		`{"allow_private_network":true}`, `{"allow_private_network":true}`)
	srv := newTokenedWebServer(t, st)

	rec := doWebFetch(t, srv, "agent-1", testToken, `{"url":"`+up.srv.URL+`/page"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// The gateway's own policy fetch carried the token...
	seen := st.seenRequests()
	require.NotEmpty(t, seen)
	for _, s := range seen {
		require.Equal(t, cpSeen{"/internal/v1/policy", testInternalToken}, s)
	}
	// ...the driver's upstream request did not.
	hs := up.headers()
	require.Len(t, hs, 1)
	require.Empty(t, hs[0].Values(InternalTokenHeader), "internal token leaked to a web upstream")
}

// The review finding: an agent points the web driver at the CP's own
// internal credentials API. The request reaches the CP from the gateway,
// but WITHOUT the internal token, so an enforcing CP refuses it.
func TestWebDriverFetchOfCPInternalAPICarriesNoToken(t *testing.T) {
	st := newCPStub(t)
	st.setWebGrant("agent-1", auth.HashCredential(testToken), `{}`,
		`{"allow_private_network":true}`, `{"allow_private_network":true}`)
	srv := newTokenedWebServer(t, st)

	target := st.srv.URL + "/internal/v1/credentials?resource=r&agent=other-agent"
	_ = doWebFetch(t, srv, "agent-1", testToken, `{"url":"`+target+`"}`)

	var driverHits int
	for _, s := range st.seenRequests() {
		switch s.path {
		case "/internal/v1/policy":
			require.Equal(t, testInternalToken, s.token, "gateway policy fetch must carry the token")
		case "/internal/v1/credentials":
			driverHits++
			require.Empty(t, s.token, "web driver request to the CP must not carry the internal token")
		default:
			t.Fatalf("unexpected CP request %+v", s)
		}
	}
	require.Equal(t, 1, driverHits, "the web driver request should have reached the CP stub")
}

// The rest driver resolves credentials through the tokened CP client and
// then calls the upstream with its own client: the CP sees the token, the
// upstream sees only the resolved credential.
func TestRestDriverUpstreamNeverGetsInternalToken(t *testing.T) {
	var (
		mu       sync.Mutex
		cpTokens []string
	)
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cpTokens = append(cpTokens, r.Header.Get(InternalTokenHeader))
		mu.Unlock()
		if r.URL.Path != "/internal/v1/credentials" {
			t.Errorf("unexpected CP path %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"resource_id":"rest-1","kind":"bearer","fields":{"token":"upstream-bearer-FAKE"}}`))
	}))
	defer cp.Close()
	up := newHeaderRecorder(t)

	d := restdriver.New(credentials.NewClient(cp.URL, 2*time.Second, testInternalToken))
	g := &policy.Grant{
		ResourceID:   "rest-1",
		ResourceType: "rest",
		Config:       json.RawMessage(`{"base_url":"` + up.srv.URL + `","auth_kind":"bearer"}`),
		Ceiling:      json.RawMessage(`{"methods":["GET"],"path_allow":["/**"],"egress_class":"internal"}`),
		Constraints:  json.RawMessage(`{"egress_class":"internal"}`),
	}
	_, err := d.Handle(context.Background(), &drivers.Request{
		Agent:     &auth.AgentPrincipal{AgentID: "agent-1"},
		Resource:  g.ResourceID,
		Operation: "call",
		Payload:   []byte(`{"method":"GET","path":"/x"}`),
		Grant:     g,
	})
	require.NoError(t, err)

	mu.Lock()
	require.Equal(t, []string{testInternalToken}, cpTokens)
	mu.Unlock()
	hs := up.headers()
	require.Len(t, hs, 1)
	require.Equal(t, "Bearer upstream-bearer-FAKE", hs[0].Get("Authorization"))
	require.Empty(t, hs[0].Values(InternalTokenHeader), "internal token leaked to a rest upstream")
}
