// S-359 PR-1 / PR-1b / PR-1c tests: control-plane second-layer checks
// on the internal API (credential + confirmation grant checks, usage
// caps), the legacy source-IP guard and the interim internal token on
// the gateway-facing /internal/v1 routes.
//
// How existing /internal tests get through the token: testConfig() sets
// GatewayInternalToken = testInternalToken and the shared request
// helpers (rawCall, doRaw, doJSONAuth, internalCall) add the header for
// /internal/v1 paths via setTestInternalToken. Tests that exercise the
// token itself use internalCallTok.
//
// How existing /internal tests get through the guard: testConfig() has
// K8sEnabled=false, so a server built without an injected pod-IP
// source runs with the guard OFF (the real dev/memory-mode behaviour).
// Tests that exercise the guard inject a fake source through
// serverDeps.internalSourceIPs (withTestGateway allows httptest's
// default RemoteAddr 192.0.2.1), which always turns the guard on.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/metrics"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	// testGatewayIP is httptest.NewRequest's default RemoteAddr host.
	testGatewayIP   = "192.0.2.1"
	testGatewayPod  = "skquad-tool-gateway-7d9f-abcde"
	testAgentPodIP  = "10.42.3.17"
	pathCredentials = "/internal/v1/credentials"
	pathConfCheck   = "/internal/v1/confirmation/check"
	pathUsage       = "/internal/v1/resource-usage"
	codeNotAllowed  = "internal_source_not_allowed"
	codeBadToken    = "internal_token_invalid"
	codeNoTokenConf = "internal_auth_unconfigured"
	// testInternalToken is testConfig()'s SKQUAD_GATEWAY_INTERNAL_TOKEN.
	testInternalToken = "test-internal-token-DO-NOT-USE" // #nosec G101 -- test fixture
)

// setTestInternalToken adds the PR-1c internal token to a request for
// an /internal/v1 path unless the test already set the header. The
// drift routes ignore it (they use their own bearer).
func setTestInternalToken(req *http.Request) {
	if strings.HasPrefix(req.URL.Path, "/internal/v1/") && req.Header.Get(internalTokenHeader) == "" {
		req.Header.Set(internalTokenHeader, testInternalToken)
	}
}

// ── fakes + helpers ──────────────────────────────────────────────────────

// fakeSourceIPs is an injectable InternalSourceIPSource.
type fakeSourceIPs struct {
	mu    sync.Mutex
	ips   map[string]string
	err   error
	calls atomic.Int32
	// block, when non-nil, holds every list until closed (singleflight).
	block chan struct{}
}

func (f *fakeSourceIPs) RunningPodIPs(context.Context) (map[string]string, error) {
	f.calls.Add(1)
	if f.block != nil {
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[string]string, len(f.ips))
	for k, v := range f.ips {
		out[k] = v
	}
	return out, nil
}

func (f *fakeSourceIPs) set(ips map[string]string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ips, f.err = ips, err
}

// withTestGateway turns the source-IP guard on with a fake pod list
// that admits httptest's default RemoteAddr (192.0.2.1) as the gateway.
func withTestGateway(deps serverDeps) serverDeps {
	deps.internalSourceIPs = &fakeSourceIPs{ips: map[string]string{testGatewayIP: testGatewayPod}}
	return deps
}

// guardCounter reads one guard decision counter child.
func guardCounter(t *testing.T, c interface{ Write(*dto.Metric) error }) float64 {
	t.Helper()
	var m dto.Metric
	require.NoError(t, c.Write(&m))
	return m.GetCounter().GetValue()
}

// fakeClock is a manually advanced guard clock.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// seedGrantedAgent creates a fresh user + squad + agent directly in
// the store and grants the agent the resource.
func seedGrantedAgent(t *testing.T, store *storage.MemoryStore, name string, res domain.RegistryResource) *domain.Agent {
	t.Helper()
	agent := seedAgent(t, store, name)
	grantAgentOn(t, store, agent.ID, res)
	return agent
}

// seedAgent creates a fresh user + squad + agent with NO grants.
func seedAgent(t *testing.T, store *storage.MemoryStore, name string) *domain.Agent {
	t.Helper()
	ctx := context.Background()
	owner, err := store.UpsertUser(ctx, &domain.User{Email: name + "-owner@example.com", Name: name + " owner", Role: domain.RoleUser})
	require.NoError(t, err)
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: name + "-squad", OwnerID: owner.ID})
	require.NoError(t, err)
	agent, err := store.CreateAgent(ctx, &domain.Agent{Name: name, SquadID: squad.ID, Role: "worker", Status: domain.AgentIdle})
	require.NoError(t, err)
	return agent
}

// grantAgentOn grants agentID an (unconstrained) permission on res.
func grantAgentOn(t *testing.T, store *storage.MemoryStore, agentID string, res domain.RegistryResource) {
	t.Helper()
	require.NoError(t, store.GrantAgentPermission(context.Background(), &domain.AgentPermission{
		AgentID: agentID, ResourceType: res.Type, ResourceID: res.ID, GrantedBy: "test",
	}))
}

// internalCall issues a request carrying the test internal token from
// remoteAddr ("" keeps httptest's default 192.0.2.1:1234).
func internalCall(t *testing.T, handler http.Handler, method, path, body, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	tok := testInternalToken
	return internalCallTok(t, handler, method, path, body, remoteAddr, &tok)
}

// internalCallTok is internalCall with an explicit token header; nil
// sends no X-Skquad-Internal-Token header at all.
func internalCallTok(t *testing.T, handler http.Handler, method, path, body, remoteAddr string, tok *string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	if tok != nil {
		req.Header.Set(internalTokenHeader, *tok)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func credPathFor(resourceID, agentID string) string {
	p := pathCredentials + "?resource=" + resourceID
	if agentID != "" {
		p += "&agent=" + agentID
	}
	return p
}

// credentialAudits returns the credentials.access audit metadata rows.
func credentialAudits(t *testing.T, store *storage.MemoryStore) []map[string]string {
	t.Helper()
	entries, err := store.ListAudit(context.Background(), "", 500)
	require.NoError(t, err)
	var out []map[string]string
	for _, e := range entries {
		if e.Action != "credentials.access" {
			continue
		}
		require.Equal(t, "system", e.ActorType)
		var md map[string]string
		require.NoError(t, json.Unmarshal(e.Metadata, &md))
		md["_resource_id"] = e.ResourceID
		md["_actor_id"] = e.ActorID
		out = append(out, md)
	}
	return out
}

func requireRecErrorCode(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Equal(t, status, rec.Code, rec.Body.String())
	require.Equal(t, code, errorEnvelope(t, rec)["code"])
}

// credFixture: guarded server, one BYO rest resource, a secret store.
type credFixture struct {
	handler http.Handler
	store   *storage.MemoryStore
	secrets *fakeResourceSecretStore
	res     domain.RegistryResource
}

func newCredFixture(t *testing.T) credFixture {
	t.Helper()
	store := storage.NewMemoryStore()
	secrets := newFakeResourceSecretStore()
	handler := newServer(testConfig(), store, withTestGateway(serverDeps{resourceSecrets: secrets}))
	res := createBYORestResource(t, handler, "s359-api")
	return credFixture{handler: handler, store: store, secrets: secrets, res: res}
}

// ── PR-1: /internal/v1/credentials ──────────────────────────────────────

func TestS359CredentialsGrantedAgentServedAndAudited(t *testing.T) {
	f := newCredFixture(t)
	agent := seedGrantedAgent(t, f.store, "granted", f.res)

	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Contains(t, rec.Body.String(), byoFakeToken)

	audits := credentialAudits(t, f.store)
	require.Len(t, audits, 1)
	md := audits[0]
	require.Equal(t, "served", md["outcome"])
	require.Equal(t, "resource", md["scope"])
	require.Equal(t, agent.ID, md["agent"])
	require.Equal(t, testGatewayIP+":1234", md["remote_addr"])
	require.Equal(t, internalCallerGuarded, md["actor"])
	require.Equal(t, testGatewayPod, md["caller_pod"])
	require.Equal(t, f.res.ID, md["_resource_id"])
	require.Equal(t, "00000000-0000-0000-0000-000000000000", md["_actor_id"], "actor_id is a uuid column: nil system UUID, caller in metadata")
	require.NotContains(t, mustMarshalString(t, audits), byoFakeToken)
}

func TestS359CredentialsUngrantedAgentForbiddenAndAudited(t *testing.T) {
	f := newCredFixture(t)
	agent := seedAgent(t, f.store, "ungranted")

	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "", "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.NotContains(t, rec.Body.String(), byoFakeToken)

	audits := credentialAudits(t, f.store)
	require.Len(t, audits, 1, "every denial must be audited")
	md := audits[0]
	require.Equal(t, "denied", md["outcome"])
	require.Equal(t, "not_granted", md["reason"])
	require.Equal(t, agent.ID, md["agent"])
	require.Equal(t, testGatewayIP+":1234", md["remote_addr"])
	require.Equal(t, internalCallerGuarded, md["actor"])
	require.Equal(t, f.res.ID, md["_resource_id"])
}

func TestS359CredentialsAgentParameterValidation(t *testing.T) {
	f := newCredFixture(t)

	cases := []struct {
		name, path, code, reason string
	}{
		{"missing agent", credPathFor(f.res.ID, ""), "bad_request", "missing_agent"},
		{"malformed agent", credPathFor(f.res.ID, "not-a-uuid"), "invalid_agent_id", "invalid_agent_id"},
		{"missing resource", pathCredentials + "?agent=11111111-1111-4111-8111-111111111111", "bad_request", "missing_resource"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := internalCall(t, f.handler, http.MethodGet, tc.path, "", "")
			requireRecErrorCode(t, rec, http.StatusBadRequest, tc.code)
		})
	}
	reasons := map[string]int{}
	for _, md := range credentialAudits(t, f.store) {
		require.Equal(t, "denied", md["outcome"])
		require.NotEmpty(t, md["remote_addr"])
		reasons[md["reason"]]++
	}
	require.Equal(t, map[string]int{"missing_agent": 1, "invalid_agent_id": 1, "missing_resource": 1}, reasons)
}

func TestS359CredentialsUniformForbiddenForUnknownAgentOrResource(t *testing.T) {
	f := newCredFixture(t)
	agent := seedGrantedAgent(t, f.store, "granted-elsewhere", f.res)

	// Well-formed but unknown agent: holds no grant.
	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, "99999999-9999-4999-8999-999999999999"), "", "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
	// Existing agent, unknown resource: same 403 (no existence oracle).
	rec = internalCall(t, f.handler, http.MethodGet, credPathFor("00000000-0000-4000-8000-000000000001", agent.ID), "", "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
	// Junk resource id: audited without hitting the uuid resource_id column.
	rec = internalCall(t, f.handler, http.MethodGet, credPathFor("../../etc", agent.ID), "", "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
	audits := credentialAudits(t, f.store)
	require.Len(t, audits, 3)
	last := audits[0]
	for _, md := range audits {
		if md["resource"] == "../../etc" {
			last = md
		}
	}
	require.Equal(t, "../../etc", last["resource"])
	require.Empty(t, last["_resource_id"])
}

func TestS359CredentialsRevokedOrDeprecatedGrantForbidden(t *testing.T) {
	f := newCredFixture(t)
	agent := seedGrantedAgent(t, f.store, "revoked", f.res)
	ctx := context.Background()

	require.Equal(t, http.StatusOK, internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "", "").Code)

	require.NoError(t, f.store.RevokeAgentPermission(ctx, agent.ID, f.res.Type, f.res.ID))
	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "", "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")

	// Re-grant, then deprecate the resource: the policy snapshot drops
	// grants on non-active resources, so the credential is refused too.
	grantAgentOn(t, f.store, agent.ID, f.res)
	require.NoError(t, f.store.DeprecateResource(ctx, f.res.Type, f.res.ID))
	rec = internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "", "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
}

func TestS359PerAgentSecretServedOnlyToGrantedAgent(t *testing.T) {
	f := newCredFixture(t)
	agentA := seedAgent(t, f.store, "agent-a")
	agentB := seedGrantedAgent(t, f.store, "agent-b", f.res)
	ownA := "fake-own-agentA-DO-NOT-USE"
	f.secrets.set(kube.ResourceAgentSecretName(f.res.ID, agentA.ID), map[string]string{"token": ownA})

	// A has its own secret but no grant: nothing is served.
	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agentA.ID), "", "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
	require.NotContains(t, rec.Body.String(), ownA)

	// B is granted: gets the resource default, never A's secret.
	code, gotB := resolveCreds(t, f.handler, f.res.ID, agentB.ID)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "resource", gotB.Scope)
	require.NotEqual(t, ownA, gotB.Fields["token"])

	// Once A is granted, A's own secret wins.
	grantAgentOn(t, f.store, agentA.ID, f.res)
	code, gotA := resolveCreds(t, f.handler, f.res.ID, agentA.ID)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "agent", gotA.Scope)
	require.Equal(t, ownA, gotA.Fields["token"])
}

// ── PR-1: /internal/v1/confirmation/check ───────────────────────────────

func TestS359ConfirmationCheckUngrantedHasNoSideEffects(t *testing.T) {
	t.Parallel()
	cfg := testConfig()
	cfg.AuthMode = config.AuthOIDC
	store := storage.NewMemoryStore()
	handler := newServer(cfg, store, withTestGateway(serverDeps{oidcAuth: headerOIDC{
		authAdmin: {Email: "admin@example.com", Name: "Admin"},
		authAlice: {Email: aliceEmail, Name: "Alice"},
		authBob:   {Email: "bob@example.com", Name: "Bob"},
	}}))
	promoteAdmin(t, store, handler, authAdmin)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedResource(t, handler, "s359-gated", "high", alice)
	agent := createAgentOf(t, handler, authBob, "s359-conf-squad")

	// A live standing grant for the pair must not short-circuit either.
	_, err := store.UpsertStandingGrant(context.Background(), &domain.StandingGrant{
		ResourceID: res.ID, AgentID: agent.ID, Tool: "write_object", CreatedBy: alice,
		ExpiresAt: time.Now().Add(24 * time.Hour),
	})
	require.NoError(t, err)

	body := fmt.Sprintf(`{"resource_id":%q,"agent_id":%q,"tool":"write_object","args_hash":%q}`, res.ID, agent.ID, confArgsHash)
	rec := internalCall(t, handler, http.MethodPost, pathConfCheck, body, "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "resource_not_granted")

	pending, err := store.ListPendingConfirmations(context.Background(), storage.ConfirmationFilter{})
	require.NoError(t, err)
	require.Empty(t, pending, "no pending confirmation row on denial")
	msgs, err := store.ListInboxMessages(context.Background(), alice, false, 100)
	require.NoError(t, err)
	require.Empty(t, msgs, "no owner inbox message on denial")

	// The denial itself is audited with the caller.
	entries, err := store.ListAudit(context.Background(), "", 200)
	require.NoError(t, err)
	var denied int
	for _, e := range entries {
		if e.Action == "confirmation.denied" {
			denied++
			require.Contains(t, string(e.Metadata), "not_granted")
			require.Contains(t, string(e.Metadata), testGatewayIP)
		}
		require.NotEqual(t, "confirmation.standing_match", e.Action)
	}
	require.Equal(t, 1, denied)

	// Malformed agent id ⇒ 400 before any lookup.
	bad := fmt.Sprintf(`{"resource_id":%q,"agent_id":"nope","tool":"t","args_hash":"h"}`, res.ID)
	requireRecErrorCode(t, internalCall(t, handler, http.MethodPost, pathConfCheck, bad, ""), http.StatusBadRequest, "invalid_agent_id")

	// Granted ⇒ the standing grant now matches (auto).
	grantAgentOn(t, store, agent.ID, res)
	rec = internalCall(t, handler, http.MethodPost, pathConfCheck, body, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"mode":"auto"`)
}

// ── PR-1: /internal/v1/resource-usage caps ──────────────────────────────

func TestS359ResourceUsageCountAndTimestampBounds(t *testing.T) {
	handler, store := newCostFixture(t)
	_, agent := createSquadWithAgent(t, handler, authAlice, "S359 Usage Squad", "s359-usage-agent")
	res := createMeteredResource(t, handler, "s359-usage", true, f64(0.01))
	post := func(extra string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"resource_id":%q,"agent_id":%q%s}`, res.ID, agent.ID, extra)
		return internalCall(t, handler, http.MethodPost, pathUsage, body, "")
	}
	calls := func() int64 {
		rows, err := store.SumMeteringByResource(context.Background(), time.Time{}, res.ID, "")
		require.NoError(t, err)
		if len(rows) == 0 {
			return 0
		}
		return rows[0].Calls
	}

	requireRecErrorCode(t, post(`,"count":0`), http.StatusBadRequest, "invalid_count")
	requireRecErrorCode(t, post(`,"count":-1`), http.StatusBadRequest, "invalid_count")
	requireRecErrorCode(t, post(`,"count":1001`), http.StatusBadRequest, "invalid_count")
	requireRecErrorCode(t, post(`,"count":1000000000`), http.StatusBadRequest, "invalid_count")
	require.EqualValues(t, 0, calls(), "rejected reports record nothing")

	require.Equal(t, http.StatusCreated, post(`,"count":1`).Code)
	require.EqualValues(t, 1, calls())
	require.Equal(t, http.StatusCreated, post(``).Code, "absent count means 1")
	require.EqualValues(t, 2, calls())
	require.Equal(t, http.StatusCreated, post(`,"count":1000`).Code)
	require.EqualValues(t, 1002, calls())

	now := time.Now().UTC()
	for _, skew := range []time.Duration{-2 * time.Hour, 2 * time.Hour, -61 * time.Minute, 61 * time.Minute} {
		rec := post(fmt.Sprintf(`,"timestamp":%q`, now.Add(skew).Format(time.RFC3339)))
		requireRecErrorCode(t, rec, http.StatusBadRequest, "timestamp_out_of_range")
	}
	require.EqualValues(t, 1002, calls())
	for _, skew := range []time.Duration{-30 * time.Minute, 30 * time.Minute} {
		rec := post(fmt.Sprintf(`,"timestamp":%q`, now.Add(skew).Format(time.RFC3339Nano)))
		require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	}
	require.EqualValues(t, 1004, calls())
}

// ── PR-1b: source-IP guard ──────────────────────────────────────────────

func TestS359GuardAllowsGatewayPodAndDeniesOthers(t *testing.T) {
	store := storage.NewMemoryStore()
	handler := newServer(testConfig(), store, withTestGateway(serverDeps{}))
	path := "/internal/v1/policy?agent=00000000-0000-0000-0000-000000000000"

	allowedBefore := guardCounter(t, metrics.InternalIPGuardDecisions.WithLabelValues("allowed", "gateway_pod"))
	deniedBefore := guardCounter(t, metrics.InternalIPGuardDecisions.WithLabelValues("denied", "not_gateway_pod"))

	// Gateway pod: reaches the handler (unknown agent ⇒ 404).
	require.Equal(t, http.StatusNotFound, internalCall(t, handler, http.MethodGet, path, "", "").Code)
	// Agent pod IP: 403 before the handler runs.
	rec := internalCall(t, handler, http.MethodGet, path, "", testAgentPodIP+":40000")
	requireRecErrorCode(t, rec, http.StatusForbidden, codeNotAllowed)
	// X-Forwarded-For is never trusted.
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = testAgentPodIP + ":40001"
	req.Header.Set("X-Forwarded-For", testGatewayIP)
	req.Header.Set("X-Real-IP", testGatewayIP)
	setTestInternalToken(req) // holds the token: only the guard decides
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	requireRecErrorCode(t, rec, http.StatusForbidden, codeNotAllowed)
	// IPv4-mapped IPv6 form of the gateway IP is the same peer.
	require.Equal(t, http.StatusNotFound, internalCall(t, handler, http.MethodGet, path, "", "[::ffff:"+testGatewayIP+"]:5555").Code)
	// Garbage RemoteAddr fails closed.
	requireRecErrorCode(t, internalCall(t, handler, http.MethodGet, path, "", "not-an-ip"), http.StatusForbidden, codeNotAllowed)

	require.InDelta(t, allowedBefore+2, guardCounter(t, metrics.InternalIPGuardDecisions.WithLabelValues("allowed", "gateway_pod")), 0.001)
	require.InDelta(t, deniedBefore+2, guardCounter(t, metrics.InternalIPGuardDecisions.WithLabelValues("denied", "not_gateway_pod")), 0.001)
}

func TestS359GuardFailsClosedOnListErrorAndEmptySet(t *testing.T) {
	src := &fakeSourceIPs{err: errors.New("apiserver: 403 forbidden")}
	clock := &fakeClock{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	handler := newServer(testConfig(), storage.NewMemoryStore(), serverDeps{internalSourceIPs: src, internalGuardNow: clock.Now})
	path := "/internal/v1/policy?agent=00000000-0000-0000-0000-000000000000"

	// List error ⇒ every source (the gateway's too) is denied.
	requireRecErrorCode(t, internalCall(t, handler, http.MethodGet, path, "", ""), http.StatusForbidden, codeNotAllowed)
	// The failure is remembered briefly (no apiserver hammering) ...
	requireRecErrorCode(t, internalCall(t, handler, http.MethodGet, path, "", ""), http.StatusForbidden, codeNotAllowed)
	require.EqualValues(t, 1, src.calls.Load())
	// ... and retried after the error TTL; recovery admits the gateway.
	src.set(map[string]string{testGatewayIP: testGatewayPod}, nil)
	clock.Advance(internalGuardErrorTTL)
	require.Equal(t, http.StatusNotFound, internalCall(t, handler, http.MethodGet, path, "", "").Code)
	require.EqualValues(t, 2, src.calls.Load())

	// A failed refresh drops the previously good set (no stale allow).
	src.set(nil, errors.New("timeout"))
	clock.Advance(time.Duration(config.DefaultInternalIPGuardTTLSeconds) * time.Second)
	requireRecErrorCode(t, internalCall(t, handler, http.MethodGet, path, "", ""), http.StatusForbidden, codeNotAllowed)

	// No Running gateway pod ⇒ empty set ⇒ deny.
	src.set(map[string]string{}, nil)
	clock.Advance(internalGuardErrorTTL)
	requireRecErrorCode(t, internalCall(t, handler, http.MethodGet, path, "", ""), http.StatusForbidden, codeNotAllowed)
}

func TestS359GuardCacheTTLAndMissRefresh(t *testing.T) {
	src := &fakeSourceIPs{ips: map[string]string{testGatewayIP: testGatewayPod}}
	clock := &fakeClock{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	g := newInternalIPGuard(src, 5*time.Second, clock.Now)
	ctx := context.Background()
	gw := testGatewayIP + ":1234"

	require.True(t, g.admit(ctx, gw).allowed)
	require.EqualValues(t, 1, src.calls.Load())
	// Within the TTL a known IP is served from cache.
	clock.Advance(4 * time.Second)
	require.True(t, g.admit(ctx, gw).allowed)
	require.EqualValues(t, 1, src.calls.Load())
	// TTL elapsed ⇒ one refresh.
	clock.Advance(time.Second)
	require.True(t, g.admit(ctx, gw).allowed)
	require.EqualValues(t, 2, src.calls.Load())

	// A new gateway pod appears. A miss on a cache younger than
	// internalGuardMissRefresh does NOT relist (bounded amplification).
	src.set(map[string]string{testGatewayIP: testGatewayPod, "10.42.0.9": "skquad-tool-gateway-new"}, nil)
	d := g.admit(ctx, "10.42.0.9:999")
	require.False(t, d.allowed)
	require.Equal(t, "not_gateway_pod", d.reason)
	require.EqualValues(t, 2, src.calls.Load())
	// After the miss-refresh window the miss relists and admits it.
	clock.Advance(internalGuardMissRefresh)
	d = g.admit(ctx, "10.42.0.9:999")
	require.True(t, d.allowed)
	require.Equal(t, "skquad-tool-gateway-new", d.pod)
	require.EqualValues(t, 3, src.calls.Load())

	// A deleted gateway pod's IP is dropped at the next refresh.
	src.set(map[string]string{"10.42.0.9": "skquad-tool-gateway-new"}, nil)
	clock.Advance(5 * time.Second)
	require.False(t, g.admit(ctx, gw).allowed)
}

func TestS359GuardSingleflightRefresh(t *testing.T) {
	src := &fakeSourceIPs{ips: map[string]string{testGatewayIP: testGatewayPod}, block: make(chan struct{})}
	g := newInternalIPGuard(src, 5*time.Second, nil)
	var wg sync.WaitGroup
	results := make(chan bool, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- g.admit(context.Background(), testGatewayIP+":1").allowed
		}()
	}
	require.Eventually(t, func() bool { return src.calls.Load() >= 1 }, time.Second, time.Millisecond)
	time.Sleep(20 * time.Millisecond) // let the other callers queue on the in-flight list
	close(src.block)
	wg.Wait()
	close(results)
	for ok := range results {
		require.True(t, ok)
	}
	require.EqualValues(t, 1, src.calls.Load(), "concurrent misses must share one pod list")
}

func TestS359GuardDisabledWhenKubernetesDisabled(t *testing.T) {
	// No injected source + K8s disabled (dev/memory mode) ⇒ guard off:
	// any source reaches the handler.
	cfg := testConfig()
	require.False(t, cfg.K8sEnabled)
	require.Nil(t, resolveInternalIPGuard(cfg, serverDeps{}))
	handler := newServer(cfg, storage.NewMemoryStore(), serverDeps{})
	rec := internalCall(t, handler, http.MethodGet, "/internal/v1/policy?agent=00000000-0000-0000-0000-000000000000", "", testAgentPodIP+":1")
	require.Equal(t, http.StatusNotFound, rec.Code)

	// Explicitly disabled with K8s on ⇒ also off (escape hatch).
	cfg.K8sEnabled = true
	cfg.InternalIPGuard = config.InternalIPGuardDisabled
	require.Nil(t, resolveInternalIPGuard(cfg, serverDeps{}))
}

func TestS359GuardFailsClosedWhenListerCannotBeBuilt(t *testing.T) {
	cfg := testConfig()
	cfg.K8sEnabled = true // auto ⇒ guard on
	cfg.K8sNamespace = "skquad-system"
	cfg.K8sAPIBase = "https://127.0.0.1:1"
	cfg.K8sTokenFile = filepath.Join(t.TempDir(), "missing-token")
	cfg.InternalIPGuardSelector = config.DefaultInternalIPGuardSelector
	g := resolveInternalIPGuard(cfg, serverDeps{})
	require.NotNil(t, g)
	d := g.admit(context.Background(), testGatewayIP+":1")
	require.False(t, d.allowed)
	require.Equal(t, "list_error", d.reason)

	// With a readable token the production lister is wired.
	tok := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tok, []byte("t"), 0o600))
	cfg.K8sTokenFile = tok
	g = resolveInternalIPGuard(cfg, serverDeps{})
	require.NotNil(t, g)
	_, isLister := g.source.(*kube.PodIPLister)
	require.True(t, isLister)
}

func TestS359DriftRoutesExemptFromGuard(t *testing.T) {
	cfg := testConfig()
	cfg.DriftIngestToken = driftTestToken
	// Deny-all guard: no gateway pod is running.
	handler := newServer(cfg, storage.NewMemoryStore(), serverDeps{internalSourceIPs: &fakeSourceIPs{ips: map[string]string{}}})

	// Drift routes answer by their bearer, not the IP guard.
	rec := doRaw(t, handler, http.MethodGet, "/internal/v1/artifact-resources", "", driftBearer(driftTestToken))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = doRaw(t, handler, http.MethodGet, "/internal/v1/artifact-resources", "", "")
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.NotContains(t, rec.Body.String(), codeNotAllowed)
	// While a gateway route from the same source is refused.
	requireRecErrorCode(t, doRaw(t, handler, http.MethodGet, "/internal/v1/policy?agent=x", "", ""), http.StatusForbidden, codeNotAllowed)
}

// TestS359EveryInternalRouteIsGuarded walks the chi router and asserts
// that every /internal/v1 route except the two bearer-protected drift
// routes is refused by a deny-all guard before its handler runs, so a
// route added later without the guard fails this test.
func TestS359EveryInternalRouteIsGuarded(t *testing.T) {
	cfg := testConfig()
	cfg.DriftIngestToken = driftTestToken
	handler := newServer(cfg, storage.NewMemoryStore(), serverDeps{internalSourceIPs: &fakeSourceIPs{ips: map[string]string{}}})
	routes, ok := handler.(chi.Routes)
	require.True(t, ok, "newServer must return the chi router")

	exempt := map[string]bool{
		"POST /internal/v1/drift-reports":     true,
		"GET /internal/v1/artifact-resources": true,
	}
	var guarded, exemptSeen []string
	err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/internal/") {
			return nil
		}
		key := method + " " + route
		path := strings.NewReplacer("{", "", "}", "").Replace(route)
		rec := internalCall(t, handler, method, path, `{}`, "")
		if exempt[key] {
			exemptSeen = append(exemptSeen, key)
			require.NotEqual(t, http.StatusForbidden, rec.Code, "%s must not be behind the IP guard", key)
			return nil
		}
		guarded = append(guarded, key)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), codeNotAllowed) {
			return fmt.Errorf("%s is not behind the source-IP guard (got %d %s)", key, rec.Code, rec.Body.String())
		}
		return nil
	})
	require.NoError(t, err)
	require.Len(t, exemptSeen, len(exempt))
	require.ElementsMatch(t, []string{
		"GET /internal/v1/policy",
		"GET /internal/v1/credentials",
		"POST /internal/v1/confirmation/check",
		"POST /internal/v1/confirmation/consume",
		"POST /internal/v1/resource-usage",
	}, guarded, "the guarded set changed: review S-359 coverage for the new route")
}

// ── PR-1c: interim internal token ───────────────────────────────────────

// tokenCounter reads one internal_token_decisions_total child.
func tokenCounter(t *testing.T, decision string) float64 {
	t.Helper()
	return guardCounter(t, metrics.InternalTokenDecisions.WithLabelValues(decision))
}

func strPtr(s string) *string { return &s }

// TestS359PR1cConfusedDeputyNeedsToken is the adversarial-review
// scenario: a request that arrives from an ADMITTED gateway pod IP (the
// gateway's web driver fetching http://<api-server>/internal/v1/... for
// an agent) but without the internal token must not read another
// agent's BYO secret.
func TestS359PR1cConfusedDeputyNeedsToken(t *testing.T) {
	f := newCredFixture(t)
	agentB := seedGrantedAgent(t, f.store, "victim-b", f.res)
	ownB := "fake-own-agentB-DO-NOT-USE"
	f.secrets.set(kube.ResourceAgentSecretName(f.res.ID, agentB.ID), map[string]string{"token": ownB})
	path := credPathFor(f.res.ID, agentB.ID)
	policyPath := "/internal/v1/policy?agent=" + agentB.ID

	missingBefore, invalidBefore, allowedBefore := tokenCounter(t, "missing"), tokenCounter(t, "invalid"), tokenCounter(t, "allowed")

	// From the gateway IP (the guard admits it), no token ⇒ 401.
	for _, p := range []string{path, policyPath} {
		rec := internalCallTok(t, f.handler, http.MethodGet, p, "", "", nil)
		requireRecErrorCode(t, rec, http.StatusUnauthorized, codeBadToken)
		require.NotContains(t, rec.Body.String(), ownB)
		require.NotContains(t, rec.Body.String(), byoFakeToken)
	}
	// Empty header value is the same as missing.
	requireRecErrorCode(t, internalCallTok(t, f.handler, http.MethodGet, path, "", "", strPtr("")), http.StatusUnauthorized, codeBadToken)

	// Wrong token (including a prefix and a longer value) ⇒ 401; neither
	// the presented nor the configured token is echoed.
	for _, wrong := range []string{"guess", testInternalToken[:len(testInternalToken)-1], testInternalToken + "x"} {
		rec := internalCallTok(t, f.handler, http.MethodGet, path, "", "", strPtr(wrong))
		requireRecErrorCode(t, rec, http.StatusUnauthorized, codeBadToken)
		require.NotContains(t, rec.Body.String(), wrong)
		require.NotContains(t, rec.Body.String(), testInternalToken)
		require.NotContains(t, rec.Body.String(), ownB)
	}
	// Token rejections never reach the handler: no credentials audit row.
	require.Empty(t, credentialAudits(t, f.store))

	// Bearer is not an accepted alternative on this direction.
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+testInternalToken)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	requireRecErrorCode(t, rec, http.StatusUnauthorized, codeBadToken)

	// Correct token from the gateway IP ⇒ served (the real gateway client).
	rec = internalCallTok(t, f.handler, http.MethodGet, path, "", "", strPtr(testInternalToken))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), ownB)

	require.InDelta(t, missingBefore+4, tokenCounter(t, "missing"), 0.001)
	require.InDelta(t, invalidBefore+3, tokenCounter(t, "invalid"), 0.001)
	require.InDelta(t, allowedBefore+1, tokenCounter(t, "allowed"), 0.001)
}

// TestS359PR1cTokenRunsBeforeGuard: a tokenless caller is refused by
// the token check and never makes the guard list pods; a token holder
// from a non-gateway IP is still refused by the guard.
func TestS359PR1cTokenRunsBeforeGuard(t *testing.T) {
	src := &fakeSourceIPs{ips: map[string]string{testGatewayIP: testGatewayPod}}
	handler := newServer(testConfig(), storage.NewMemoryStore(), serverDeps{internalSourceIPs: src})
	path := "/internal/v1/policy?agent=00000000-0000-0000-0000-000000000000"

	requireRecErrorCode(t, internalCallTok(t, handler, http.MethodGet, path, "", testAgentPodIP+":1", nil), http.StatusUnauthorized, codeBadToken)
	require.EqualValues(t, 0, src.calls.Load(), "a tokenless caller must not trigger a gateway pod list")

	requireRecErrorCode(t, internalCall(t, handler, http.MethodGet, path, "", testAgentPodIP+":1"), http.StatusForbidden, codeNotAllowed)
	require.Equal(t, http.StatusNotFound, internalCall(t, handler, http.MethodGet, path, "", "").Code)
}

// TestS359PR1cUnconfiguredTokenFailsClosed: a CP without
// SKQUAD_GATEWAY_INTERNAL_TOKEN answers 503 on every guarded route,
// whatever the caller sends.
func TestS359PR1cUnconfiguredTokenFailsClosed(t *testing.T) {
	for _, configured := range []string{"", "   "} {
		cfg := testConfig()
		cfg.GatewayInternalToken = configured
		handler := newServer(cfg, storage.NewMemoryStore(), withTestGateway(serverDeps{}))
		before := tokenCounter(t, "unconfigured")
		for _, tok := range []*string{nil, strPtr(""), strPtr("anything"), strPtr(testInternalToken)} {
			rec := internalCallTok(t, handler, http.MethodGet, "/internal/v1/policy?agent=00000000-0000-0000-0000-000000000000", "", "", tok)
			requireRecErrorCode(t, rec, http.StatusServiceUnavailable, codeNoTokenConf)
		}
		require.InDelta(t, before+4, tokenCounter(t, "unconfigured"), 0.001)
	}
}

// TestS359PR1cTokenIndependentOfGuard is the architect's condition: the
// IP guard's off switch (explicit disable, or dev/memory mode) never
// disables the token check.
func TestS359PR1cTokenIndependentOfGuard(t *testing.T) {
	path := "/internal/v1/policy?agent=00000000-0000-0000-0000-000000000000"
	disabled := testConfig()
	disabled.K8sEnabled = true
	disabled.InternalIPGuard = config.InternalIPGuardDisabled
	devMode := testConfig() // K8sEnabled=false ⇒ guard auto-off

	for name, cfg := range map[string]*config.Config{"guard disabled": disabled, "dev mode": devMode} {
		t.Run(name, func(t *testing.T) {
			require.Nil(t, resolveInternalIPGuard(cfg, serverDeps{}), "precondition: the IP guard is off")
			handler := newServer(cfg, storage.NewMemoryStore(), serverDeps{})
			for _, src := range []string{"", testAgentPodIP + ":1"} {
				requireRecErrorCode(t, internalCallTok(t, handler, http.MethodGet, path, "", src, nil), http.StatusUnauthorized, codeBadToken)
				requireRecErrorCode(t, internalCallTok(t, handler, http.MethodGet, path, "", src, strPtr("wrong")), http.StatusUnauthorized, codeBadToken)
				require.Equal(t, http.StatusNotFound, internalCall(t, handler, http.MethodGet, path, "", src).Code, "token holder reaches the handler")
			}

			// Guard off AND no token configured ⇒ still fail closed.
			noTok := *cfg
			noTok.GatewayInternalToken = ""
			h2 := newServer(&noTok, storage.NewMemoryStore(), serverDeps{})
			requireRecErrorCode(t, internalCallTok(t, h2, http.MethodGet, path, "", "", nil), http.StatusServiceUnavailable, codeNoTokenConf)
		})
	}
}

// TestS359PR1cEveryInternalRouteRequiresToken walks the router (sibling
// of TestS359EveryInternalRouteIsGuarded): with the guard admitting the
// caller, every gateway-facing /internal/v1 route refuses a missing or
// wrong token before its handler runs, and answers 503 when the CP has
// no token. The drift routes keep their own bearer.
func TestS359PR1cEveryInternalRouteRequiresToken(t *testing.T) {
	cfg := testConfig()
	cfg.DriftIngestToken = driftTestToken
	handler := newServer(cfg, storage.NewMemoryStore(), withTestGateway(serverDeps{}))
	unconf := testConfig()
	unconf.GatewayInternalToken = ""
	unconfHandler := newServer(unconf, storage.NewMemoryStore(), withTestGateway(serverDeps{}))
	routes, ok := handler.(chi.Routes)
	require.True(t, ok, "newServer must return the chi router")

	exempt := map[string]bool{
		"POST /internal/v1/drift-reports":     true,
		"GET /internal/v1/artifact-resources": true,
	}
	var tokenGated []string
	err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, "/internal/") {
			return nil
		}
		key := method + " " + route
		path := strings.NewReplacer("{", "", "}", "").Replace(route)
		noTok := internalCallTok(t, handler, method, path, `{}`, "", nil)
		if exempt[key] {
			if strings.Contains(noTok.Body.String(), codeBadToken) {
				return fmt.Errorf("%s is a drift route; it must not require the gateway internal token", key)
			}
			return nil
		}
		tokenGated = append(tokenGated, key)
		for label, rec := range map[string]*httptest.ResponseRecorder{
			"missing": noTok,
			"wrong":   internalCallTok(t, handler, method, path, `{}`, "", strPtr("wrong-token")),
		} {
			if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), codeBadToken) {
				return fmt.Errorf("%s does not require the internal token (%s token: got %d %s)", key, label, rec.Code, rec.Body.String())
			}
		}
		if rec := internalCall(t, unconfHandler, method, path, `{}`, ""); rec.Code != http.StatusServiceUnavailable ||
			!strings.Contains(rec.Body.String(), codeNoTokenConf) {
			return fmt.Errorf("%s does not fail closed without a configured token (got %d %s)", key, rec.Code, rec.Body.String())
		}
		if rec := internalCall(t, handler, method, path, `{}`, ""); rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), codeNotAllowed) {
			return fmt.Errorf("%s refused a token holder from the gateway IP (got %d %s)", key, rec.Code, rec.Body.String())
		}
		return nil
	})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{
		"GET /internal/v1/policy",
		"GET /internal/v1/credentials",
		"POST /internal/v1/confirmation/check",
		"POST /internal/v1/confirmation/consume",
		"POST /internal/v1/resource-usage",
	}, tokenGated, "the token-gated set changed: review S-359 coverage for the new route")
}

// ── PR-1c: /internal/v1/confirmation/consume re-checks the grant ────────

func TestS359ConfirmationConsumeGrantRevoked(t *testing.T) {
	handler, store := confHarness(t)
	alice := userIDOf(t, handler, authAlice)
	ctx := context.Background()

	for _, mode := range []string{"approve-once", "approve-standing"} {
		t.Run(mode, func(t *testing.T) {
			res := createOwnedResource(t, handler, "s359-consume-"+mode, "high", alice)
			agent := createAgentOf(t, handler, authBob, "s359-consume-squad-"+mode)
			grantAgentOn(t, store, agent.ID, res)

			checked := checkConfirmation(t, handler, res.ID, agent.ID, "write_object", confArgsHash)
			require.Equal(t, "pending", checked.Mode)
			doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/confirmations/"+checked.ConfirmationID+"/"+mode, nil, http.StatusOK, &map[string]any{})

			// The grant is revoked between the owner's approval and the
			// gateway's consume: the approval must not release the call.
			require.NoError(t, store.RevokeAgentPermission(ctx, agent.ID, res.Type, res.ID))
			got := consumeConfirmationHTTP(t, handler, checked.ConfirmationID, confArgsHash)
			require.False(t, got.Allowed)
			require.Equal(t, "grant_revoked", got.Reason)
			require.Empty(t, got.Mode)

			// Not claimed: an approved_once row stays unconsumed.
			conf, err := store.GetPendingConfirmation(ctx, checked.ConfirmationID)
			require.NoError(t, err)
			require.Nil(t, conf.ConsumedAt)

			// The denial is audited with the confirmation id.
			entries, err := store.ListAudit(ctx, "", 500)
			require.NoError(t, err)
			var found bool
			for _, e := range entries {
				if e.Action == "confirmation.denied" && strings.Contains(string(e.Metadata), checked.ConfirmationID) {
					found = true
					require.Contains(t, string(e.Metadata), "grant_revoked")
				}
			}
			require.True(t, found, "grant_revoked consume must be audited")

			// Re-granted ⇒ the (still unclaimed) approval releases the call.
			grantAgentOn(t, store, agent.ID, res)
			got = consumeConfirmationHTTP(t, handler, checked.ConfirmationID, confArgsHash)
			require.True(t, got.Allowed, got.Reason)
		})
	}

	// A deprecated resource counts as no active grant too.
	res := createOwnedResource(t, handler, "s359-consume-deprecated", "high", alice)
	agent := createAgentOf(t, handler, authBob, "s359-consume-squad-deprecated")
	grantAgentOn(t, store, agent.ID, res)
	checked := checkConfirmation(t, handler, res.ID, agent.ID, "write_object", confArgsHash)
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/confirmations/"+checked.ConfirmationID+"/approve-once", nil, http.StatusOK, &map[string]any{})
	require.NoError(t, store.DeprecateResource(ctx, res.Type, res.ID))
	got := consumeConfirmationHTTP(t, handler, checked.ConfirmationID, confArgsHash)
	require.False(t, got.Allowed)
	require.Equal(t, "grant_revoked", got.Reason)
}
