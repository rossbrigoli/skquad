package browser

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/skquad-ai/skquad/tool-gateway/internal/drivers"
	"github.com/skquad-ai/skquad/tool-gateway/internal/policy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	paAgent   = "0b3f5f3e-7a51-4c55-9a0e-2f7b1d6c9a10"
	paKey     = "0123456789abcdef0123456789abcdef"
	paPrevKey = "fedcba9876543210fedcba9876543210"
)

func paConfig() PerAgentConfig {
	return PerAgentConfig{
		Enabled: true, Namespace: "skquad-browser", NamePrefix: "browser-", Port: 8090,
		Key: []byte(paKey),
	}
}

// newPerAgentDriver routes every agent to srv (the test stand-in for the
// agent's pod) and counts calls that reach the grant's url instead.
func newPerAgentDriver(t *testing.T, f *fakeService, pa PerAgentConfig) (*Driver, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	d := NewWithPerAgent("", pa)
	d.podHTTP = &http.Client{Timeout: Timeout}
	d.podBase = func(string, string) string { return srv.URL }
	return d, srv
}

// sharedTrap is the grant's url. Per-agent mode must never call it.
func sharedTrap(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// The vector is shared with the operator's TestBrowserPodToken
// (operator/internal/controller/browser_test.go): both sides must derive
// the same token.
func TestBrowserPodTokenVector(t *testing.T) {
	assert.Equal(t, "31e596040ee8ad308a3d88bf9bfa68d2f781a9ad13d492671ebdb9b3fdbb413e",
		BrowserPodToken([]byte(paKey), paAgent))
}

func TestPodBaseURLIsFullyQualified(t *testing.T) {
	assert.Equal(t, "http://browser-"+paAgent+".skquad-browser.svc.cluster.local.:8090", paConfig().podBaseURL(paAgent, "skquad-browser"))
}

func TestPerAgentConfigValidate(t *testing.T) {
	require.NoError(t, paConfig().Validate())
	for name, mut := range map[string]func(*PerAgentConfig){
		"no key":        func(c *PerAgentConfig) { c.Key = nil },
		"short key":     func(c *PerAgentConfig) { c.Key = []byte("short") },
		"bad namespace": func(c *PerAgentConfig) { c.Namespace = "Skquad.Browser" },
		"empty ns":      func(c *PerAgentConfig) { c.Namespace = "" },
		"prefix dot":    func(c *PerAgentConfig) { c.NamePrefix = "evil.example.com." },
		"prefix too long": func(c *PerAgentConfig) {
			c.NamePrefix = "a234567890123456789012345678-"
		},
		"bad port": func(c *PerAgentConfig) { c.Port = 0 },
	} {
		c := paConfig()
		mut(&c)
		assert.Error(t, c.Validate(), name)
	}
}

func TestPerAgentUnconfiguredFailsClosed(t *testing.T) {
	trap, hits := sharedTrap(t)
	pa := paConfig()
	pa.Key = []byte("too-short")
	d := NewWithPerAgent("shared-internal-token", pa)
	require.Error(t, d.PerAgentError())
	_, err := d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, browserGrant(trap.URL, "", "")))
	assert.Equal(t, "browser_unconfigured", deniedReason(t, err))
	assert.Zero(t, *hits, "never falls back to the shared Service")
}

func TestPerAgentRoutesToOwnPodWithDerivedToken(t *testing.T) {
	f := newFakeService(BrowserPodToken([]byte(paKey), paAgent))
	d, _ := newPerAgentDriver(t, f, paConfig())
	trap, hits := sharedTrap(t)

	resp, err := d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://example.com"},"task_id":"t1"}`, browserGrant(trap.URL+"/mcp", "", "")))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Zero(t, *hits, "the grant url is ignored")
	require.Len(t, f.createAuth, 1)
	assert.Equal(t, "Bearer "+BrowserPodToken([]byte(paKey), paAgent), f.createAuth[0])
	creates := f.snapshotCreates()
	require.Len(t, creates, 1)
	assert.Equal(t, paAgent, creates[0]["agent_id"])
	require.Len(t, f.mcpArgs, 1)
	assert.Equal(t, "tok1", f.mcpArgs[0]["session"])
}

func TestPerAgentWorksWithoutGrantURL(t *testing.T) {
	f := newFakeService(BrowserPodToken([]byte(paKey), paAgent))
	d, _ := newPerAgentDriver(t, f, paConfig())
	g := browserGrant("", "", "")
	g.Config = []byte(`{"driver":"browser"}`)
	_, err := d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, g))
	require.NoError(t, err)
}

func TestPerAgentRejectsNonUUIDAgent(t *testing.T) {
	f := newFakeService(BrowserPodToken([]byte(paKey), paAgent))
	d, _ := newPerAgentDriver(t, f, paConfig())
	for _, id := range []string{"agent-1", "0B3F5F3E-7A51-4C55-9A0E-2F7B1D6C9A10", paAgent + ".evil", "x." + paAgent} {
		_, err := d.Handle(context.Background(), callReq(id, `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, browserGrant("", "", "")))
		assert.Equal(t, "agent_identity_invalid", deniedReason(t, err), id)
	}
	assert.Empty(t, f.createAuth)
}

func TestPerAgentClampsSessionsToOne(t *testing.T) {
	f := newFakeService(BrowserPodToken([]byte(paKey), paAgent))
	d, _ := newPerAgentDriver(t, f, paConfig())
	g := browserGrant("", `{"max_sessions_per_agent":5}`, "")
	_, err := d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://a.example"},"task_id":"t1"}`, g))
	require.NoError(t, err)
	_, err = d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://b.example"},"task_id":"t2"}`, g))
	assert.Equal(t, "session_limit", deniedReason(t, err))
}

func TestPerAgentKeyRotationRetriesPreviousKey(t *testing.T) {
	// The pod still holds the token from the previous K.
	f := newFakeService(BrowserPodToken([]byte(paPrevKey), paAgent))
	pa := paConfig()
	pa.PreviousKey = []byte(paPrevKey)
	d, _ := newPerAgentDriver(t, f, pa)
	_, err := d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, browserGrant("", "", "")))
	require.NoError(t, err)
	require.Len(t, f.createAuth, 2)
	assert.Equal(t, "Bearer "+BrowserPodToken([]byte(paKey), paAgent), f.createAuth[0])
	assert.Equal(t, "Bearer "+BrowserPodToken([]byte(paPrevKey), paAgent), f.createAuth[1])
	sess := d.sessions[paAgent]
	require.Len(t, sess, 1)
	assert.Equal(t, BrowserPodToken([]byte(paPrevKey), paAgent), sess[0].ctrlToken, "close goes back with the token that created the session")

	// Without a previous key, a 401 is a plain failure (no second try).
	f2 := newFakeService(BrowserPodToken([]byte(paPrevKey), paAgent))
	d2, _ := newPerAgentDriver(t, f2, paConfig())
	_, err = d2.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, browserGrant("", "", "")))
	require.Error(t, err)
	assert.Len(t, f2.createAuth, 1)
}

func TestPerAgentUnreachablePodIsBrowserStarting(t *testing.T) {
	// A closed port: connection refused, like a Service with no ready
	// endpoint.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())

	d := NewWithPerAgent("", paConfig())
	d.podBase = func(string, string) string { return "http://" + addr }
	_, err = d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, browserGrant("", "", "")))
	var ue *drivers.UnavailableError
	require.True(t, errors.As(err, &ue), "got %v", err)
	assert.Equal(t, ReasonBrowserStarting, ue.Reason)
	assert.Equal(t, StartingRetryAfter, ue.RetryAfter)
}

func TestSharedModeUnreachableStaysAnError(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())

	d := New("internal-tok")
	_, err = d.Handle(context.Background(), callReq("agent-1", `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, browserGrant("http://"+addr, "", "")))
	require.Error(t, err)
	var ue *drivers.UnavailableError
	assert.False(t, errors.As(err, &ue), "flag off: unchanged 502 path")
}

func TestIsPodUnreachable(t *testing.T) {
	assert.True(t, isPodUnreachable(&net.DNSError{Err: "no such host", IsNotFound: true}))
	assert.True(t, isPodUnreachable(&net.OpError{Op: "dial", Err: errors.New("refused")}))
	assert.False(t, isPodUnreachable(&net.OpError{Op: "read", Err: errors.New("reset")}))
	assert.False(t, isPodUnreachable(errors.New("browser_failed: upstream status 500")))
	assert.False(t, isPodUnreachable(nil))
}

func TestPerAgentSessionInvalidRecreatesOnce(t *testing.T) {
	f := newFakeService(BrowserPodToken([]byte(paKey), paAgent))
	d, _ := newPerAgentDriver(t, f, paConfig())
	g := browserGrant("", "", "")
	_, err := d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://a.example"}}`, g))
	require.NoError(t, err)

	// Pod restart: every session token is gone.
	f.mu.Lock()
	f.validTokens = map[string]bool{}
	f.mu.Unlock()
	resp, err := d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.extract","arguments":{}}`, g))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Len(t, f.snapshotCreates(), 2, "one re-create")
	assert.Equal(t, "tok2", f.mcpArgs[len(f.mcpArgs)-1]["session"])

	// A pod that keeps answering session_invalid is retried only once.
	f.mu.Lock()
	f.rpcErrByTool["browser.extract"] = [2]any{ErrCodeSessionInvalid, "gone"}
	f.mu.Unlock()
	_, err = d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.extract","arguments":{}}`, g))
	assert.Equal(t, "session_invalid", deniedReason(t, err))
	assert.Len(t, f.snapshotCreates(), 3)
}

func TestSharedModeSessionInvalidIsNotRetried(t *testing.T) {
	f := newFakeService("internal-tok")
	d, srv := newTestDriver(f, t)
	g := browserGrant(srv.URL, "", "")
	_, err := d.Handle(context.Background(), callReq("agent-1", `{"tool":"browser.navigate","arguments":{"url":"https://a.example"}}`, g))
	require.NoError(t, err)
	f.mu.Lock()
	f.validTokens = map[string]bool{}
	f.mu.Unlock()
	_, err = d.Handle(context.Background(), callReq("agent-1", `{"tool":"browser.extract","arguments":{}}`, g))
	assert.Equal(t, "session_invalid", deniedReason(t, err))
	assert.Len(t, f.snapshotCreates(), 1)
}

func TestPerAgentSessionPinnedToIssuingPod(t *testing.T) {
	f := newFakeService(BrowserPodToken([]byte(paKey), paAgent))
	d, _ := newPerAgentDriver(t, f, paConfig())
	g := browserGrant("", "", "")
	_, err := d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://a.example"}}`, g))
	require.NoError(t, err)

	// The routing answer changes (another instance); the live session's
	// calls and its close still go to the pod that issued it.
	other, otherHits := sharedTrap(t)
	d.podBase = func(string, string) string { return other.URL }
	_, err = d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.extract","arguments":{}}`, g))
	require.NoError(t, err)
	assert.Zero(t, *otherHits)

	// Expired: the stale close goes to the issuing pod with its token.
	d.now = func() time.Time { return time.Now().Add(48 * time.Hour) }
	_, _ = d.Handle(context.Background(), callReq(paAgent, `{"tool":"browser.extract","arguments":{}}`, g))
	f.mu.Lock()
	closed := len(f.closedIDs)
	f.mu.Unlock()
	assert.Equal(t, 1, closed)
}

// ADR-0030: browser pods in the agent's squad namespace.

func squadModeConfig() PerAgentConfig {
	c := paConfig()
	c.InSquadNamespace = true
	c.Namespace = ""
	return c
}

func callReqInSquad(agentID, squadNamespace, payload string, grant *policy.Grant) *drivers.Request {
	req := callReq(agentID, payload, grant)
	req.Agent.Snapshot = &policy.Snapshot{AgentID: agentID, SquadNamespace: squadNamespace}
	return req
}

func TestSquadModeValidateNeedsNoBrowserNamespace(t *testing.T) {
	require.NoError(t, squadModeConfig().Validate())
}

func TestSquadModePodNamespace(t *testing.T) {
	c := squadModeConfig()
	ns, ok := c.podNamespace("team-a")
	assert.True(t, ok)
	assert.Equal(t, "team-a", ns)
	assert.Equal(t, "http://browser-"+paAgent+".team-a.svc.cluster.local.:8090", c.podBaseURL(paAgent, ns))
	for _, bad := range []string{"", "Team-A", "team.a", "evil.example.com.", "-team", "a234567890123456789012345678901234567890123456789012345678901234"} {
		_, ok := c.podNamespace(bad)
		assert.False(t, ok, bad)
	}
	// Browser-namespace mode ignores the snapshot's namespace.
	ns, ok = paConfig().podNamespace("team-a")
	assert.True(t, ok)
	assert.Equal(t, "skquad-browser", ns)
}

func TestSquadModeRoutesToSquadNamespace(t *testing.T) {
	f := newFakeService(BrowserPodToken([]byte(paKey), paAgent))
	d, srv := newPerAgentDriver(t, f, squadModeConfig())
	var gotNamespace string
	d.podBase = func(_, namespace string) string {
		gotNamespace = namespace
		return srv.URL
	}
	trap, hits := sharedTrap(t)
	resp, err := d.Handle(context.Background(), callReqInSquad(paAgent, "team-a", `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, browserGrant(trap.URL+"/mcp", "", "")))
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "team-a", gotNamespace)
	assert.Zero(t, *hits)
}

func TestSquadModeUnknownNamespaceFailsClosed(t *testing.T) {
	for name, req := range map[string]func(*policy.Grant) *drivers.Request{
		"no snapshot": func(g *policy.Grant) *drivers.Request {
			return callReq(paAgent, `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, g)
		},
		"empty namespace": func(g *policy.Grant) *drivers.Request {
			return callReqInSquad(paAgent, "", `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, g)
		},
		"not a DNS label": func(g *policy.Grant) *drivers.Request {
			return callReqInSquad(paAgent, "evil.example.com", `{"tool":"browser.navigate","arguments":{"url":"https://example.com"}}`, g)
		},
	} {
		f := newFakeService(BrowserPodToken([]byte(paKey), paAgent))
		d, _ := newPerAgentDriver(t, f, squadModeConfig())
		podCalls := 0
		d.podBase = func(string, string) string { podCalls++; return "http://127.0.0.1:1" }
		trap, hits := sharedTrap(t)
		_, err := d.Handle(context.Background(), req(browserGrant(trap.URL+"/mcp", "", "")))
		assert.Equal(t, ReasonNamespaceUnknown, deniedReason(t, err), name)
		assert.Zero(t, podCalls, name)
		assert.Zero(t, *hits, "%s: never falls back to the shared Service", name)
	}
}
