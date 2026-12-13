package httpapi

// S-361 (SEC-0.4): dev auth mode is fenced. It serves the dev principal
// (platform admin) only to loopback callers unless DevAuthAllowRemote is
// set, never to a request that presents agent credentials, and break-glass
// still runs ahead of it.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	remoteAddrIPv4LB  = "127.0.0.1:40001"
	remoteAddrIPv6LB  = "[::1]:40002"
	remoteAddrPodPeer = "10.42.0.17:40003"
)

// devAuthHandler builds a dev-mode server whose remote switch the test can
// flip after setup: the server keeps the *config.Config pointer.
func devAuthHandler(t *testing.T) (http.Handler, *config.Config, *fakeCRWriter) {
	t.Helper()
	cfg := testConfig()
	cfg.DevAuthAllowRemote = false
	fw := &fakeCRWriter{}
	return newServer(cfg, storage.NewMemoryStore(), serverDeps{crWriter: fw}), cfg, fw
}

func devGet(handler http.Handler, path, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = remoteAddr
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return serve(handler, req)
}

func requireDevPrincipal(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var me domain.User
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &me))
	require.Equal(t, "dev@skquad.local", me.Email)
	require.Equal(t, domain.RolePlatformAdmin, me.Role)
}

func TestDevAuthServesLoopbackCallers(t *testing.T) {
	handler, _, _ := devAuthHandler(t)
	for _, addr := range []string{remoteAddrIPv4LB, remoteAddrIPv6LB, "127.0.0.9:1", "[::ffff:127.0.0.1]:1"} {
		t.Run(addr, func(t *testing.T) {
			requireDevPrincipal(t, devGet(handler, pathAuthMe, addr, nil))
		})
	}
}

func TestDevAuthRefusesRemoteCallersByDefault(t *testing.T) {
	handler, _, _ := devAuthHandler(t)
	for _, tc := range []struct {
		name, addr string
		headers    map[string]string
	}{
		{"pod peer", remoteAddrPodPeer, nil},
		{"LAN peer", remoteAddrLAN, nil},
		{"IPv6 peer", "[2001:db8::1]:443", nil},
		{"unparseable peer", "not-an-address", nil},
		// Forwarding headers are never trusted for the loopback decision.
		{"forged X-Forwarded-For", remoteAddrPodPeer, map[string]string{"X-Forwarded-For": "127.0.0.1", "X-Real-IP": "127.0.0.1"}},
		// Any bearer is ignored in dev mode: it does not open the door either.
		{"with a bearer", remoteAddrPodPeer, map[string]string{"Authorization": bearerPrefix + "anything"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := devGet(handler, pathAuthMe, tc.addr, tc.headers)
			require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
			require.Equal(t, "dev_auth_loopback_only", errorCode(t, rec))
		})
	}

	// A mutation is refused too, and nothing is created.
	req := newAgentRequest("", "", http.MethodPost, pathSquads, map[string]any{"name": "remote"})
	req.RemoteAddr = remoteAddrPodPeer
	rec := serve(handler, req)
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
	var squads []domain.Squad
	require.NoError(t, json.Unmarshal(devGet(handler, pathSquads, remoteAddrIPv4LB, nil).Body.Bytes(), &squads))
	require.Empty(t, squads)
}

func TestDevAuthAllowRemoteServesRemoteCallers(t *testing.T) {
	handler, cfg, _ := devAuthHandler(t)
	cfg.DevAuthAllowRemote = true
	requireDevPrincipal(t, devGet(handler, pathAuthMe, remoteAddrPodPeer, nil))
	requireDevPrincipal(t, devGet(handler, pathAuthMe, remoteAddrIPv4LB, nil))
}

// A request carrying agent credentials is never upgraded to the dev
// principal on a human route, with or without the remote switch and from
// loopback too. Agent routes keep their own agent auth.
func TestDevAuthNeverUpgradesAgentCredentials(t *testing.T) {
	handler, cfg, fw := devAuthHandler(t)
	cfg.DevAuthAllowRemote = true // setup runs through httptest's 192.0.2.1
	agentID, token := agentWithCredential(t, handler, fw, "S-361 squad", "S-361 agent")

	humanRoutes := []struct{ method, path string }{
		{http.MethodGet, pathAuthMe},
		{http.MethodGet, pathSquads},
		{http.MethodGet, pathAgentsPrefix + agentID + "/chat"},
		{http.MethodPost, pathSquads},
		{http.MethodGet, pathAdminTools},
	}
	for _, allowRemote := range []bool{true, false} {
		cfg.DevAuthAllowRemote = allowRemote
		for _, addr := range []string{remoteAddrPodPeer, remoteAddrIPv4LB} {
			for _, rt := range humanRoutes {
				for name, tok := range map[string]string{"valid credential": token, "no bearer": "", "bogus bearer": "nope"} {
					req := newAgentRequest(agentID, tok, rt.method, rt.path, map[string]any{"name": "agent-made"})
					req.RemoteAddr = addr
					rec := serve(handler, req)
					require.Equal(t, http.StatusUnauthorized, rec.Code,
						"allowRemote=%v addr=%s %s %s (%s): %s", allowRemote, addr, rt.method, rt.path, name, rec.Body.String())
					require.Equal(t, "agent_credentials_not_accepted", errorCode(t, rec))
				}
			}
		}
	}

	// The agent's own routes still authenticate it, remote and with the
	// remote switch off.
	cfg.DevAuthAllowRemote = false
	req := newAgentRequest(agentID, token, http.MethodGet, pathMyTools, nil)
	req.RemoteAddr = remoteAddrPodPeer
	rec := serve(handler, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	req = newAgentRequest(agentID, "wrong", http.MethodGet, pathMyTasks, nil)
	req.RemoteAddr = remoteAddrPodPeer
	require.Equal(t, http.StatusUnauthorized, serve(handler, req).Code)

	// Nothing an agent sent created a squad.
	var squads []domain.Squad
	require.NoError(t, json.Unmarshal(devGet(handler, pathSquads, remoteAddrIPv4LB, nil).Body.Bytes(), &squads))
	require.Len(t, squads, 1)
	require.Equal(t, "S-361 squad", squads[0].Name)
}

// The runtime's bearer credential is an agent credential even when the
// agent-id header is left off: it is refused on human routes with the remote
// switch on or off, from loopback or a pod peer, whatever the scheme's case.
// A bearer that is not an agent credential (the dev web UI sends whatever
// the user pasted) is ignored as before.
func TestDevAuthRefusesAgentBearerWithoutHeader(t *testing.T) {
	handler, cfg, fw := devAuthHandler(t)
	cfg.DevAuthAllowRemote = true // setup runs through httptest's 192.0.2.1
	agentID, token := agentWithCredential(t, handler, fw, "S-361 bearer squad", "S-361 bearer agent")

	for _, allowRemote := range []bool{true, false} {
		cfg.DevAuthAllowRemote = allowRemote
		for _, addr := range []string{remoteAddrPodPeer, remoteAddrIPv4LB} {
			for _, scheme := range []string{"Bearer ", "bearer ", "BEARER  "} {
				for _, rt := range []struct{ method, path string }{
					{http.MethodGet, pathAuthMe},
					{http.MethodPost, pathSquads},
				} {
					req := newAgentRequest("", "", rt.method, rt.path, map[string]any{"name": "agent-made"})
					req.Header.Set("Authorization", scheme+token)
					req.RemoteAddr = addr
					rec := serve(handler, req)
					require.Equal(t, http.StatusUnauthorized, rec.Code,
						"allowRemote=%v addr=%s scheme=%q %s %s: %s", allowRemote, addr, scheme, rt.method, rt.path, rec.Body.String())
					require.Equal(t, "agent_credentials_not_accepted", errorCode(t, rec))
				}
			}
		}
	}

	// A non-agent bearer still gets the dev principal where dev mode serves.
	cfg.DevAuthAllowRemote = true
	requireDevPrincipal(t, devGet(handler, pathAuthMe, remoteAddrPodPeer, map[string]string{"Authorization": bearerPrefix + "dev-ui-token"}))
	cfg.DevAuthAllowRemote = false
	requireDevPrincipal(t, devGet(handler, pathAuthMe, remoteAddrIPv4LB, map[string]string{"Authorization": bearerPrefix + "dev-ui-token"}))

	// The agent's own routes still accept the credential.
	req := newAgentRequest(agentID, token, http.MethodGet, pathMyTools, nil)
	req.RemoteAddr = remoteAddrPodPeer
	rec := serve(handler, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var squads []domain.Squad
	require.NoError(t, json.Unmarshal(devGet(handler, pathSquads, remoteAddrIPv4LB, nil).Body.Bytes(), &squads))
	require.Len(t, squads, 1)
}

// credentialLookupFailingStore fails the agent-credential lookup so the
// test can prove dev mode fails closed when it cannot tell.
type credentialLookupFailingStore struct {
	*storage.MemoryStore
}

func (credentialLookupFailingStore) AgentCredentialHashExists(context.Context, string) (bool, error) {
	return false, errors.New("lookup down")
}

func TestDevAuthFailsClosedWhenCredentialLookupFails(t *testing.T) {
	cfg := testConfig()
	cfg.DevAuthAllowRemote = true
	handler := newServer(cfg, credentialLookupFailingStore{storage.NewMemoryStore()}, serverDeps{crWriter: &fakeCRWriter{}})

	rec := devGet(handler, pathAuthMe, remoteAddrIPv4LB, map[string]string{"Authorization": bearerPrefix + "some-token"})
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	require.Equal(t, "credentials_check_unavailable", errorCode(t, rec))

	// Without a bearer there is nothing to look up.
	requireDevPrincipal(t, devGet(handler, pathAuthMe, remoteAddrIPv4LB, nil))
}

// Break-glass runs before the auth-mode switch, so it works in dev mode
// from a remote, allowlisted peer with the remote switch off.
func TestDevAuthBreakGlassStillFirst(t *testing.T) {
	cfg := bgConfig(true)
	cfg.AuthMode = config.AuthDev
	cfg.DevAuthAllowRemote = false
	handler := NewWithOIDCAuthenticator(cfg, storage.NewMemoryStore(), fakeOIDC{err: errors.New("unused")})

	rec := bgPost(t, handler, pathBreakglassLogin,
		map[string]string{"username": bgUser, "password": bgPassword}, remoteAddrCGNAT, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.NotEmpty(t, out.Token)

	me := bgGet(t, handler, pathAuthMe, remoteAddrCGNAT, map[string]string{"Authorization": bearerPrefix + out.Token})
	require.Equal(t, http.StatusOK, me.Code, me.Body.String())
	var user domain.User
	require.NoError(t, json.Unmarshal(me.Body.Bytes(), &user))
	require.Equal(t, "break-glass", user.Name)
	require.Equal(t, domain.RolePlatformAdmin, user.Role)

	// Without the token the same remote peer is refused by dev mode.
	rec = bgGet(t, handler, pathAuthMe, remoteAddrCGNAT, nil)
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, "dev_auth_loopback_only", errorCode(t, rec))

	// A forged break-glass-shaped token is rejected by break-glass itself,
	// even from loopback where dev mode would otherwise admit the caller.
	rec = bgGet(t, handler, pathAuthMe, remoteAddrIPv4LB, map[string]string{"Authorization": bearerPrefix + out.Token + "x"})
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
}

func TestIsLoopbackPeer(t *testing.T) {
	for addr, want := range map[string]bool{
		remoteAddrIPv4LB:       true,
		remoteAddrIPv6LB:       true,
		"127.0.0.1":            true,
		"[::ffff:127.0.0.1]:1": true,
		remoteAddrPodPeer:      false,
		"[::]:1":               false,
		"0.0.0.0:1":            false,
		"":                     false,
		"localhost:80":         false,
	} {
		require.Equal(t, want, isLoopbackPeer(addr), addr)
	}
}
