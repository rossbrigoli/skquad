package httpapi

// S-359 (ADR-0021): the gateway authenticates its own CP calls with its
// projected ServiceAccount token, NEVER sends the shared internal token
// to the CP (release N+1), and never puts either on driver traffic. The
// driver property is what stops an agent from making the gateway's web
// driver fetch the CP's /internal/v1 API with the gateway's authority:
// such a request carries no workload token, so the CP refuses it.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/auth"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/boundary"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/cpclient"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/credentials"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	restdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/rest"
	webdriver "github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/web"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

const (
	testInternalToken = "internal-token-FAKE" // #nosec G101 -- fake test value
	testSAToken       = "projected-sa-token-FAKE"
	testSABearer      = "Bearer " + testSAToken
)

// testCPEndpoint is the gateway's production CP endpoint shape
// (cpclient.WorkloadEndpoint) for a fake CP at baseURL.
func testCPEndpoint(t *testing.T, baseURL string) cpclient.Endpoint {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "cp-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(testSAToken), 0o600))
	return cpclient.WorkloadEndpoint(baseURL, tokenFile)
}

// headerRecorder is an upstream that records the headers of every
// request it receives.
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

// newIdentityWebServer is a gateway with the production CP client shape
// (workload identity) and the shared token configured for its own
// inbound endpoints, as in the cluster.
func newIdentityWebServer(t *testing.T, st *cpStub) *Server {
	t.Helper()
	pc := policy.NewEndpointClient(testCPEndpoint(t, st.srv.URL), time.Hour, 2*time.Second)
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

// requireNoGatewayCredential fails when h carries the gateway's workload
// token or the shared internal token.
func requireNoGatewayCredential(t *testing.T, h http.Header, where string) {
	t.Helper()
	require.Empty(t, h.Values(InternalTokenHeader), "shared internal token leaked to %s", where)
	require.NotEqual(t, testSABearer, h.Get("Authorization"), "workload token leaked to %s", where)
}

func TestWebDriverUpstreamNeverGetsGatewayCredentials(t *testing.T) {
	up := newHeaderRecorder(t)
	st := newCPStub(t)
	st.setWebGrant("agent-1", auth.HashCredential(testToken), `{}`,
		`{"allow_private_network":true}`, `{"allow_private_network":true}`)
	srv := newIdentityWebServer(t, st)

	rec := doWebFetch(t, srv, "agent-1", testToken, `{"url":"`+up.srv.URL+`/page"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	// The gateway's own policy fetch carried the workload token and never
	// the shared token...
	seen := st.seenRequests()
	require.NotEmpty(t, seen)
	for _, s := range seen {
		require.Equal(t, cpSeen{"/internal/v1/policy", testSABearer, ""}, s)
	}
	// ...the driver's upstream request carried neither.
	hs := up.headers()
	require.Len(t, hs, 1)
	requireNoGatewayCredential(t, hs[0], "a web upstream")
}

// The review finding: an agent points the web driver at the CP's own
// internal credentials API. The request reaches the CP from the gateway,
// but WITHOUT the gateway's workload token, so the CP refuses it.
func TestWebDriverFetchOfCPInternalAPICarriesNoGatewayCredential(t *testing.T) {
	st := newCPStub(t)
	st.setWebGrant("agent-1", auth.HashCredential(testToken), `{}`,
		`{"allow_private_network":true}`, `{"allow_private_network":true}`)
	srv := newIdentityWebServer(t, st)

	target := st.srv.URL + "/internal/v1/credentials?resource=r&agent=other-agent"
	_ = doWebFetch(t, srv, "agent-1", testToken, `{"url":"`+target+`"}`)

	var driverHits int
	for _, s := range st.seenRequests() {
		switch s.path {
		case "/internal/v1/policy":
			require.Equal(t, cpSeen{s.path, testSABearer, ""}, s, "gateway policy fetch: workload token only")
		case "/internal/v1/credentials":
			driverHits++
			require.Empty(t, s.shared, "web driver request to the CP must not carry the shared token")
			require.NotEqual(t, testSABearer, s.auth, "web driver request to the CP must not carry the workload token")
		default:
			t.Fatalf("unexpected CP request %+v", s)
		}
	}
	require.Equal(t, 1, driverHits, "the web driver request should have reached the CP stub")
}

// The rest driver resolves credentials through the CP client and then
// calls the upstream with its own client: the CP sees the workload token
// (never the shared one), the upstream sees only the resolved credential.
func TestRestDriverUpstreamNeverGetsGatewayCredentials(t *testing.T) {
	var (
		mu     sync.Mutex
		cpSeen []http.Header
	)
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cpSeen = append(cpSeen, r.Header.Clone())
		mu.Unlock()
		if r.URL.Path != "/internal/v1/credentials" {
			t.Errorf("unexpected CP path %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"resource_id":"rest-1","kind":"bearer","fields":{"token":"upstream-bearer-FAKE"}}`))
	}))
	defer cp.Close()
	up := newHeaderRecorder(t)

	d := restdriver.New(credentials.NewEndpointClient(testCPEndpoint(t, cp.URL), 2*time.Second))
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
	require.Len(t, cpSeen, 1)
	require.Equal(t, testSABearer, cpSeen[0].Get("Authorization"))
	require.Empty(t, cpSeen[0].Values(InternalTokenHeader), "the shared token must never reach the CP")
	mu.Unlock()
	hs := up.headers()
	require.Len(t, hs, 1)
	require.Equal(t, "Bearer upstream-bearer-FAKE", hs[0].Get("Authorization"))
	requireNoGatewayCredential(t, hs[0], "a rest upstream")
}
