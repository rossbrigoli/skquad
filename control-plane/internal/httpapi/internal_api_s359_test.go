// S-359 PR-1 tests: control-plane second-layer checks on the internal
// API (credential + confirmation grant checks, usage caps). Release N+1
// removed the PR-1b source-IP guard and the PR-1c inbound shared token;
// these handlers are now served only on the internal listener, so the
// requests below go through it as the tool gateway (newTestServer and
// setTestGatewayToken, internal_test_harness_test.go).
package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/kube"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	pathCredentials = "/internal/v1/credentials"
	pathConfCheck   = "/internal/v1/confirmation/check"
	pathUsage       = "/internal/v1/resource-usage"
	// testInternalToken is testConfig()'s SKQUAD_GATEWAY_INTERNAL_TOKEN
	// (the CP→gateway direction). The internal listener must refuse it.
	testInternalToken = "test-internal-token-DO-NOT-USE" // #nosec G101 -- test fixture
	// sharedTokenHeader is the header the CP→gateway direction carries
	// the shared token in (mcpInternalAuthHeader).
	sharedTokenHeader = mcpInternalAuthHeader
	// httptestRemoteAddr is httptest.NewRequest's default RemoteAddr.
	httptestRemoteAddr = "192.0.2.1:1234"
)

// ── fakes + helpers ──────────────────────────────────────────────────────

// guardCounter reads one counter child.
func guardCounter(t *testing.T, c interface{ Write(*dto.Metric) error }) float64 {
	t.Helper()
	var m dto.Metric
	require.NoError(t, c.Write(&m))
	return m.GetCounter().GetValue()
}

// fakeClock is a manually advanced clock.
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

// internalCall issues a request to handler as the tool gateway: for a
// gateway route on /internal/v1, setTestGatewayToken presents the test
// gateway's workload token.
func internalCall(t *testing.T, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	setTestGatewayToken(req)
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

// credFixture: test server, one BYO rest resource, a secret store.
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
	handler := newTestServer(testConfig(), store, serverDeps{resourceSecrets: secrets})
	res := createBYORestResource(t, handler, "s359-api")
	return credFixture{handler: handler, store: store, secrets: secrets, res: res}
}

// ── PR-1: /internal/v1/credentials ──────────────────────────────────────

func TestS359CredentialsGrantedAgentServedAndAudited(t *testing.T) {
	f := newCredFixture(t)
	agent := seedGrantedAgent(t, f.store, "granted", f.res)

	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.Contains(t, rec.Body.String(), byoFakeToken)

	audits := credentialAudits(t, f.store)
	require.Len(t, audits, 1)
	md := audits[0]
	require.Equal(t, "served", md["outcome"])
	require.Equal(t, "resource", md["scope"])
	require.Equal(t, agent.ID, md["agent"])
	require.Equal(t, httptestRemoteAddr, md["remote_addr"])
	require.Equal(t, testGatewayActor(), md["actor"])
	require.NotContains(t, md, "caller_pod", "release N+1: no source-IP guard, no pod attribution")
	require.Equal(t, f.res.ID, md["_resource_id"])
	require.Equal(t, "00000000-0000-0000-0000-000000000000", md["_actor_id"], "actor_id is a uuid column: nil system UUID, caller in metadata")
	require.NotContains(t, mustMarshalString(t, audits), byoFakeToken)
}

func TestS359CredentialsUngrantedAgentForbiddenAndAudited(t *testing.T) {
	f := newCredFixture(t)
	agent := seedAgent(t, f.store, "ungranted")

	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
	require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	require.NotContains(t, rec.Body.String(), byoFakeToken)

	audits := credentialAudits(t, f.store)
	require.Len(t, audits, 1, "every denial must be audited")
	md := audits[0]
	require.Equal(t, "denied", md["outcome"])
	require.Equal(t, "not_granted", md["reason"])
	require.Equal(t, agent.ID, md["agent"])
	require.Equal(t, httptestRemoteAddr, md["remote_addr"])
	require.Equal(t, testGatewayActor(), md["actor"])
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
			rec := internalCall(t, f.handler, http.MethodGet, tc.path, "")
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
	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, "99999999-9999-4999-8999-999999999999"), "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
	// Existing agent, unknown resource: same 403 (no existence oracle).
	rec = internalCall(t, f.handler, http.MethodGet, credPathFor("00000000-0000-4000-8000-000000000001", agent.ID), "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
	// Junk resource id: audited without hitting the uuid resource_id column.
	rec = internalCall(t, f.handler, http.MethodGet, credPathFor("../../etc", agent.ID), "")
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

	require.Equal(t, http.StatusOK, internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "").Code)

	require.NoError(t, f.store.RevokeAgentPermission(ctx, agent.ID, f.res.Type, f.res.ID))
	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")

	// Re-grant, then deprecate the resource: the policy snapshot drops
	// grants on non-active resources, so the credential is refused too.
	grantAgentOn(t, f.store, agent.ID, f.res)
	require.NoError(t, f.store.DeprecateResource(ctx, f.res.Type, f.res.ID))
	rec = internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agent.ID), "")
	requireRecErrorCode(t, rec, http.StatusForbidden, "credential_not_granted")
}

func TestS359PerAgentSecretServedOnlyToGrantedAgent(t *testing.T) {
	f := newCredFixture(t)
	agentA := seedAgent(t, f.store, "agent-a")
	agentB := seedGrantedAgent(t, f.store, "agent-b", f.res)
	ownA := "fake-own-agentA-DO-NOT-USE"
	f.secrets.set(kube.ResourceAgentSecretName(f.res.ID, agentA.ID), map[string]string{"token": ownA})

	// A has its own secret but no grant: nothing is served.
	rec := internalCall(t, f.handler, http.MethodGet, credPathFor(f.res.ID, agentA.ID), "")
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
	handler := newTestServer(cfg, store, serverDeps{oidcAuth: headerOIDC{
		authAdmin: {Email: "admin@example.com", Name: "Admin"},
		authAlice: {Email: aliceEmail, Name: "Alice"},
		authBob:   {Email: "bob@example.com", Name: "Bob"},
	}})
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
	rec := internalCall(t, handler, http.MethodPost, pathConfCheck, body)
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
			require.Contains(t, string(e.Metadata), httptestRemoteAddr)
			require.Contains(t, string(e.Metadata), testGatewaySA)
		}
		require.NotEqual(t, "confirmation.standing_match", e.Action)
	}
	require.Equal(t, 1, denied)

	// Malformed agent id ⇒ 400 before any lookup.
	bad := fmt.Sprintf(`{"resource_id":%q,"agent_id":"nope","tool":"t","args_hash":"h"}`, res.ID)
	requireRecErrorCode(t, internalCall(t, handler, http.MethodPost, pathConfCheck, bad), http.StatusBadRequest, "invalid_agent_id")

	// Granted ⇒ the standing grant now matches (auto).
	grantAgentOn(t, store, agent.ID, res)
	rec = internalCall(t, handler, http.MethodPost, pathConfCheck, body)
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
		return internalCall(t, handler, http.MethodPost, pathUsage, body)
	}
	calls := func() int64 {
		rows, err := store.SumMeteringByResource(context.Background(), time.Time{}, time.Time{}, res.ID, "")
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

// ── PR-1: /internal/v1/confirmation/consume re-checks the grant ─────────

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
