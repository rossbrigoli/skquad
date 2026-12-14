// S-391: a grant request's requested_scope gets the same no-escalation
// check as PUT /agents/{id}/permissions, at creation (400, also before
// auto-approval) and again at each approval step (409, request stays
// pending) because the ceiling may narrow while the request waits.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const pathGrantRequests = "/api/v1/grant-requests"

type scopeErrorBody struct {
	Error      map[string]string `json:"error"`
	Violations []struct {
		Field string `json:"field"`
		Code  string `json:"code"`
	} `json:"violations"`
}

// createOwnedRest registers a rest resource whose ceiling allows the given
// methods, with an owner attribute and risk tier.
func createOwnedRest(t *testing.T, handler http.Handler, name, tier, ownerID string, methods ...string) domain.RegistryResource {
	t.Helper()
	var res domain.RegistryResource
	doJSONAuth(t, handler, authAdmin, http.MethodPost, registryBase+"rest", map[string]any{
		"name":            name,
		"risk_tier":       tier,
		"owner_user_id":   ownerID,
		"endpoint_config": map[string]any{"base_url": "https://api.example.com"},
		"policy_ceiling":  map[string]any{"methods": methods, "egress_class": "public"},
	}, http.StatusCreated, &res)
	return res
}

func narrowRestCeiling(t *testing.T, handler http.Handler, resourceID string, methods ...string) {
	t.Helper()
	doJSONAuth(t, handler, authAdmin, http.MethodPatch, registryBase+"rest/"+resourceID, map[string]any{
		"policy_ceiling": map[string]any{"methods": methods, "egress_class": "public"},
	}, http.StatusOK, &domain.RegistryResource{})
}

func postGrantRequestRaw(t *testing.T, handler http.Handler, authz, resourceID, agentID, scope string) (int, scopeErrorBody) {
	t.Helper()
	body := `{"resource_id":"` + resourceID + `","agent_id":"` + agentID + `"`
	if scope != "" {
		body += `,"requested_scope":` + scope
	}
	body += `}`
	rec := rawCall(t, handler, http.MethodPost, pathGrantRequests, body, authz, "")
	var out scopeErrorBody
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func postGrantAction(t *testing.T, handler http.Handler, authz, requestID, action string) (int, scopeErrorBody) {
	t.Helper()
	rec := rawCall(t, handler, http.MethodPost, pathGrantRequests+"/"+requestID+"/"+action, "{}", authz, "")
	var out scopeErrorBody
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func grantRequestState(t *testing.T, store *storage.MemoryStore, id string) domain.GrantRequestState {
	t.Helper()
	req, err := store.GetGrantRequest(context.Background(), id)
	require.NoError(t, err)
	return req.State
}

func grantConstraintsOf(t *testing.T, store *storage.MemoryStore, agentID, resourceID string) json.RawMessage {
	t.Helper()
	perms, err := store.ListAgentPermissions(context.Background(), agentID)
	require.NoError(t, err)
	for _, p := range perms {
		if p.ResourceID == resourceID {
			return p.Constraints
		}
	}
	t.Fatalf("no grant for agent %s on resource %s", agentID, resourceID)
	return nil
}

func TestGrantRequestScopeValidatedAtCreation(t *testing.T) {
	t.Parallel()
	handler, store := grantHarness(t, nil)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedRest(t, handler, "scope-create", "medium", alice, "GET")
	agent := createAgentOf(t, handler, authBob, "scope-create-squad")

	cases := []struct {
		name, scope, field, code string
	}{
		{"escalating method", `{"methods":["GET","POST"]}`, "constraints.methods", "not_subset"},
		{"unknown key", `{"hosts":["evil.example"]}`, "constraints.hosts", "unknown_key"},
		{"non-object scope", `["GET"]`, "constraints", "invalid_json"},
	}
	for _, tc := range cases {
		code, body := postGrantRequestRaw(t, handler, authBob, res.ID, agent.ID, tc.scope)
		require.Equal(t, http.StatusBadRequest, code, tc.name)
		require.Equal(t, codeGrantEscalation, body.Error["code"], tc.name)
		require.Equal(t, msgGrantEscalation, body.Error["message"], tc.name)
		require.NotEmpty(t, body.Violations, tc.name)
		require.Equal(t, tc.field, body.Violations[0].Field, tc.name)
		require.Equal(t, tc.code, body.Violations[0].Code, tc.name)
	}

	// No request row was written and nobody was notified.
	reqs, err := store.ListGrantRequests(context.Background(), storage.GrantRequestFilter{})
	require.NoError(t, err)
	require.Empty(t, reqs)
	require.Empty(t, inboxKinds(t, store, alice))

	// A narrowing scope is accepted as before.
	var created domain.GrantRequest
	doJSONAuth(t, handler, authBob, http.MethodPost, pathGrantRequests, map[string]any{
		"resource_id":     res.ID,
		"agent_id":        agent.ID,
		"requested_scope": map[string]any{"methods": []string{"GET"}},
	}, http.StatusCreated, &created)
	require.Equal(t, domain.GrantRequestPendingOwner, created.State)
}

func TestGrantRequestScopeValidatedBeforeAutoApprove(t *testing.T) {
	t.Parallel()
	handler, store := grantHarness(t, nil)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedRest(t, handler, "scope-byo", "low", alice, "GET")
	agent := createAgentOf(t, handler, authAlice, "scope-byo-squad")

	// BYO low tier would auto-approve; the escalating scope is refused
	// first and no grant is written.
	code, body := postGrantRequestRaw(t, handler, authAlice, res.ID, agent.ID, `{"methods":["GET","DELETE"]}`)
	require.Equal(t, http.StatusBadRequest, code)
	require.Equal(t, codeGrantEscalation, body.Error["code"])
	require.False(t, hasGrant(t, store, agent.ID, res.ID))

	code, _ = postGrantRequestRaw(t, handler, authAlice, res.ID, agent.ID, `"GET"`)
	require.Equal(t, http.StatusBadRequest, code)
	require.False(t, hasGrant(t, store, agent.ID, res.ID))

	// A JSON-null scope inherits the ceiling and is stored as {}.
	code, _ = postGrantRequestRaw(t, handler, authAlice, res.ID, agent.ID, `null`)
	require.Equal(t, http.StatusOK, code)
	require.JSONEq(t, `{}`, string(grantConstraintsOf(t, store, agent.ID, res.ID)))

	// A valid scope still auto-approves and lands as the constraints
	// (a second agent: an existing grant row is not rewritten).
	other := createAgentOf(t, handler, authAlice, "scope-byo-squad-2")
	code, _ = postGrantRequestRaw(t, handler, authAlice, res.ID, other.ID, `{"methods":["GET"],"egress_class":"public"}`)
	require.Equal(t, http.StatusOK, code)
	require.JSONEq(t, `{"methods":["GET"],"egress_class":"public"}`, string(grantConstraintsOf(t, store, other.ID, res.ID)))
}

func TestGrantRequestOwnerApprovalRefusedAfterCeilingNarrowed(t *testing.T) {
	t.Parallel()
	handler, store := grantHarness(t, nil)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedRest(t, handler, "scope-narrow", "medium", alice, "GET", "POST")
	agent := createAgentOf(t, handler, authBob, "scope-narrow-squad")

	var created domain.GrantRequest
	doJSONAuth(t, handler, authBob, http.MethodPost, pathGrantRequests, map[string]any{
		"resource_id":     res.ID,
		"agent_id":        agent.ID,
		"requested_scope": map[string]any{"methods": []string{"GET", "POST"}},
	}, http.StatusCreated, &created)

	narrowRestCeiling(t, handler, res.ID, "GET")

	code, body := postGrantAction(t, handler, authAlice, created.ID, "approve-owner")
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, codeGrantScopeExceedsCeiling, body.Error["code"])
	require.NotEmpty(t, body.Violations)
	require.Equal(t, "constraints.methods", body.Violations[0].Field)
	require.Equal(t, domain.GrantRequestPendingOwner, grantRequestState(t, store, created.ID))
	require.False(t, hasGrant(t, store, agent.ID, res.ID))

	// Platform admins acting at the owner step get the same answer.
	code, _ = postGrantAction(t, handler, authAdmin, created.ID, "approve-owner")
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, domain.GrantRequestPendingOwner, grantRequestState(t, store, created.ID))

	// The request is still pending, so its owner can deny it.
	var denied domain.GrantRequest
	doJSONAuth(t, handler, authAlice, http.MethodPost, pathGrantRequests+"/"+created.ID+"/deny", map[string]any{"reason": "ceiling narrowed"}, http.StatusOK, &denied)
	require.Equal(t, domain.GrantRequestDenied, denied.State)
	require.False(t, hasGrant(t, store, agent.ID, res.ID))
}

func TestGrantRequestAdminApprovalRefusedAfterCeilingNarrowed(t *testing.T) {
	t.Parallel()
	handler, store := grantHarness(t, nil)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedRest(t, handler, "scope-narrow-high", "high", alice, "GET", "POST")
	agent := createAgentOf(t, handler, authBob, "scope-high-squad")

	var created domain.GrantRequest
	doJSONAuth(t, handler, authBob, http.MethodPost, pathGrantRequests, map[string]any{
		"resource_id":     res.ID,
		"agent_id":        agent.ID,
		"requested_scope": map[string]any{"methods": []string{"POST"}},
	}, http.StatusCreated, &created)
	// The owner step passes while the ceiling still covers the scope.
	doJSONAuth(t, handler, authAlice, http.MethodPost, pathGrantRequests+"/"+created.ID+"/approve-owner", nil, http.StatusOK, &domain.GrantRequest{})
	require.Equal(t, domain.GrantRequestPendingAdmin, grantRequestState(t, store, created.ID))

	narrowRestCeiling(t, handler, res.ID, "GET")

	code, body := postGrantAction(t, handler, authAdmin, created.ID, "approve-admin")
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, codeGrantScopeExceedsCeiling, body.Error["code"])
	require.Equal(t, "constraints.methods", body.Violations[0].Field)
	require.Equal(t, domain.GrantRequestPendingAdmin, grantRequestState(t, store, created.ID))
	require.False(t, hasGrant(t, store, agent.ID, res.ID))

	var denied domain.GrantRequest
	doJSONAuth(t, handler, authAdmin, http.MethodPost, pathGrantRequests+"/"+created.ID+"/deny", map[string]any{"reason": "ceiling narrowed"}, http.StatusOK, &denied)
	require.Equal(t, domain.GrantRequestDenied, denied.State)
}

func TestGrantRequestOwnerHandOffRefusedAfterCeilingNarrowed(t *testing.T) {
	t.Parallel()
	handler, store := grantHarness(t, nil)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedRest(t, handler, "scope-handoff", "high", alice, "GET", "POST")
	agent := createAgentOf(t, handler, authBob, "scope-handoff-squad")

	var created domain.GrantRequest
	doJSONAuth(t, handler, authBob, http.MethodPost, pathGrantRequests, map[string]any{
		"resource_id":     res.ID,
		"agent_id":        agent.ID,
		"requested_scope": map[string]any{"methods": []string{"POST"}},
	}, http.StatusCreated, &created)
	narrowRestCeiling(t, handler, res.ID, "GET")

	// High tier: the owner step does not hand an escalating scope on to
	// the admins either.
	code, body := postGrantAction(t, handler, authAlice, created.ID, "approve-owner")
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, codeGrantScopeExceedsCeiling, body.Error["code"])
	require.Equal(t, domain.GrantRequestPendingOwner, grantRequestState(t, store, created.ID))
}

// Shape and escalation checks for mcp scopes run through the same helper
// the permissions PUT uses (grantConstraintViolations); materializeGrant
// refuses them on its own as defence in depth.
func TestMaterializeGrantRefusesInvalidMCPScope(t *testing.T) {
	t.Parallel()
	s := &Server{store: storage.NewMemoryStore()}
	resource := &domain.RegistryResource{
		ID:            "33333333-3333-3333-3333-333333333333",
		Type:          domain.ResMCP,
		PolicyCeiling: json.RawMessage(`{"tools_allow":["search","read"]}`),
	}
	for name, scope := range map[string]string{
		"tools_allow beyond ceiling": `{"tools_allow":["search","delete_all"]}`,
		"non-object per_tool entry":  `{"per_tool":{"search":"yes"}}`,
		"non-object per_tool":        `{"per_tool":["search"]}`,
	} {
		err := s.materializeGrant(context.Background(), "agent-1", resource, "user-1", json.RawMessage(scope))
		var scopeErr *grantScopeError
		require.ErrorAs(t, err, &scopeErr, name)
		require.NotEmpty(t, scopeErr.violations, name)
	}
	require.Empty(t, grantConstraintViolations(resource, json.RawMessage(`{"tools_allow":["search"]}`)))
}

// S-449: grantLookupErr keeps the 404 mapping that createGrantRequest and
// loadGrantRequestAndResource used inline.
func TestGrantLookupErr(t *testing.T) {
	t.Parallel()
	if got := grantLookupErr(storage.ErrNotFound); got != errGrantRequestNotFound {
		t.Fatalf("ErrNotFound: got %v, want errGrantRequestNotFound", got)
	}
	wrapped := fmt.Errorf("get agent: %w", storage.ErrNotFound)
	if got := grantLookupErr(wrapped); got != errGrantRequestNotFound {
		t.Fatalf("wrapped ErrNotFound: got %v, want errGrantRequestNotFound", got)
	}
	other := errors.New("connection reset")
	if got := grantLookupErr(other); got != other {
		t.Fatalf("other error: got %v, want it unchanged", got)
	}
}
