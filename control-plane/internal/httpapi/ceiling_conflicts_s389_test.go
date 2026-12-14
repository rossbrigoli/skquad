package httpapi

// S-389: a ceiling update that existing grants exceed is refused with
// the list of those grants; nothing is written and no grant is shrunk.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type ceilingConflictBody struct {
	Error     map[string]string      `json:"error"`
	Conflicts []ceilingGrantConflict `json:"conflicts"`
}

func setGrant(t *testing.T, store *storage.MemoryStore, agentID string, res domain.RegistryResource, constraints string) {
	t.Helper()
	p := domain.AgentPermission{AgentID: agentID, ResourceType: res.Type, ResourceID: res.ID, GrantedBy: "test"}
	if constraints != "" {
		p.Constraints = json.RawMessage(constraints)
	}
	// The grant stands for one written under an older, wider ceiling, so
	// the store's own check is off here.
	require.NoError(t, store.SetAgentPermissions(storage.WithUncheckedGrantWrites(context.Background()), agentID, []domain.AgentPermission{p}))
}

func TestCeilingNarrowingRefusedWhileGrantsExceedIt(t *testing.T) {
	t.Parallel()
	handler, store := grantHarness(t, nil)
	alice := userIDOf(t, handler, authAlice)
	res := createOwnedRest(t, handler, "ceiling-conflict", "medium", alice, "GET", "POST")
	wide := seedAgent(t, store, "s389-wide")
	inherit := seedAgent(t, store, "s389-inherit")
	setGrant(t, store, wide.ID, res, `{"methods":["POST"]}`)
	setGrant(t, store, inherit.ID, res, "") // inherits the ceiling: never conflicts

	patch := func(methods ...string) (int, ceilingConflictBody) {
		body, _ := json.Marshal(map[string]any{"policy_ceiling": map[string]any{"methods": methods, "egress_class": "public"}})
		rec := rawCall(t, handler, http.MethodPatch, registryBase+"rest/"+res.ID, string(body), authAdmin, "")
		var out ceilingConflictBody
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, body := patch("GET")
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "ceiling_conflicts_grants", body.Error["code"])
	require.Len(t, body.Conflicts, 1)
	c := body.Conflicts[0]
	require.Equal(t, wide.ID, c.AgentID)
	require.Equal(t, "s389-wide", c.AgentName)
	require.Equal(t, wide.SquadID, c.SquadID)
	require.NotEmpty(t, c.GrantID)
	require.Equal(t, "constraints.methods", c.Violations[0].Field)

	// Nothing written: the ceiling and the grant are as they were.
	stored, err := store.GetResource(context.Background(), domain.ResRest, res.ID)
	require.NoError(t, err)
	require.Contains(t, string(stored.PolicyCeiling), "POST")
	require.JSONEq(t, `{"methods":["POST"]}`, string(grantConstraintsOf(t, store, wide.ID, res.ID)))

	// A narrowing the grants fit in goes through.
	code, _ = patch("POST")
	require.Equal(t, http.StatusOK, code)

	// Once the wide grant is narrowed away, the original narrowing passes.
	setGrant(t, store, wide.ID, res, `{"methods":["GET"]}`)
	code, _ = patch("GET")
	require.Equal(t, http.StatusOK, code)

	// A PATCH that does not touch the ceiling or config skips the check.
	setGrant(t, store, wide.ID, res, `{"methods":["POST"]}`) // as if written under an old ceiling
	rec := rawCall(t, handler, http.MethodPatch, registryBase+"rest/"+res.ID, `{"description":"x"}`, authAdmin, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

func TestMCPApproveToolsRefusedWhileGrantsExceedIt(t *testing.T) {
	handler, store, _, _ := driftHandler(t)
	res := createTypedResource(t, handler, "mcp", mcpBody("s389-mcp", map[string]any{"tools_allow": []string{"a", "b", "merge_pull"}}))
	agent := seedAgent(t, store, "s389-mcp-agent")
	setGrant(t, store, agent.ID, res, `{"tools_allow":["merge_pull"]}`)

	rec := doRawJSON(t, handler, http.MethodPost, approvePath(res.ID), `{"tools_allow":["a","b"]}`)
	require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	var body ceilingConflictBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "ceiling_conflicts_grants", body.Error["code"])
	require.Len(t, body.Conflicts, 1)
	require.Equal(t, agent.ID, body.Conflicts[0].AgentID)
	require.Contains(t, rec.Body.String(), "merge_pull")
	require.Equal(t, []string{"a", "b", "merge_pull"}, ceilingAllow(t, getMCPResource(t, handler, res.ID)), "ceiling unchanged")
	require.Empty(t, auditByAction(t, store, mcpAuditToolsApproved))

	rec = doRawJSON(t, handler, http.MethodPost, approvePath(res.ID), `{"tools_allow":["a","merge_pull"]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
}

// storeGrantFixture is a bare Server over a memory store with one agent
// and one rest resource, for the store-side checks (S-389 lock).
func storeGrantFixture(t *testing.T, ceiling string) (*Server, *storage.MemoryStore, *domain.Agent, *domain.RegistryResource) {
	t.Helper()
	ctx := context.Background()
	store := storage.NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "s389-lock@example.com"})
	require.NoError(t, err)
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "S389 lock", OwnerID: user.ID, Namespace: "squad-s389-lock"})
	require.NoError(t, err)
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "s389-lock-agent"})
	require.NoError(t, err)
	res, err := store.CreateResource(ctx, &domain.RegistryResource{
		Type: domain.ResRest, Name: "s389-lock", Manifest: json.RawMessage(`{}`),
		PolicyCeiling: json.RawMessage(ceiling), Status: domain.ResourceActive, RegisteredBy: user.ID,
	})
	require.NoError(t, err)
	return &Server{store: store}, store, agent, res
}

// The handler's check ran against a ceiling that has since narrowed: the
// store refuses under the lock, and approval answers like its own check.
func TestMaterializeGrantRefusedWhenCeilingNarrowedAfterCheck(t *testing.T) {
	t.Parallel()
	s, store, agent, res := storeGrantFixture(t, `{"methods":["GET"],"egress_class":"public"}`)
	stale := *res
	stale.PolicyCeiling = json.RawMessage(`{"methods":["GET","POST"],"egress_class":"public"}`)

	err := s.materializeGrant(context.Background(), agent.ID, &stale, "user-1", json.RawMessage(`{"methods":["POST"]}`))
	var scopeErr *grantScopeError
	require.ErrorAs(t, err, &scopeErr)
	require.True(t, scopeErr.atApproval)
	require.Equal(t, "constraints.methods", scopeErr.violations[0].Field)
	perms, listErr := store.ListPermissionsByResource(context.Background(), domain.ResRest, res.ID)
	require.NoError(t, listErr)
	require.Empty(t, perms)

	rec := httptest.NewRecorder()
	writeGrantError(rec, err)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Contains(t, rec.Body.String(), codeGrantScopeExceedsCeiling)
}

// The permissions PUT maps the store's refusal to its own 400.
func TestWriteStorageErrorGrantCeiling(t *testing.T) {
	t.Parallel()
	_, store, agent, res := storeGrantFixture(t, `{"methods":["GET"],"egress_class":"public"}`)
	err := store.SetAgentPermissions(context.Background(), agent.ID, []domain.AgentPermission{{
		AgentID: agent.ID, ResourceType: domain.ResRest, ResourceID: res.ID, GrantedBy: "u", Constraints: json.RawMessage(`{"methods":["POST"]}`),
	}})
	require.Error(t, err)
	rec := httptest.NewRecorder()
	writeStorageError(rec, err)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	var body struct {
		Error      map[string]string `json:"error"`
		Violations []map[string]any  `json:"violations"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, codeGrantEscalation, body.Error["code"])
	require.Equal(t, "constraints.methods", body.Violations[0]["field"])
}

// A grant written after the handler's pre-check is caught by the store
// check, and the answer names it like the pre-check does.
func TestStoreResourceUpdateRefusesGrantWrittenAfterPreCheck(t *testing.T) {
	t.Parallel()
	s, store, agent, res := storeGrantFixture(t, `{"methods":["GET","POST"],"egress_class":"public"}`)
	next := *res
	next.PolicyCeiling = json.RawMessage(`{"methods":["GET"],"egress_class":"public"}`)
	r := httptest.NewRequest(http.MethodPatch, "/", nil)

	conflicts, err := s.ceilingGrantConflicts(r.Context(), &next)
	require.NoError(t, err)
	require.Empty(t, conflicts, "pre-check passes: no grants yet")
	require.NoError(t, store.SetAgentPermissions(context.Background(), agent.ID, []domain.AgentPermission{{
		AgentID: agent.ID, ResourceType: domain.ResRest, ResourceID: res.ID, GrantedBy: "u", Constraints: json.RawMessage(`{"methods":["POST"]}`),
	}}))

	rec := httptest.NewRecorder()
	_, ok := s.storeResourceUpdate(rec, r, &next, true)
	require.False(t, ok)
	require.Equal(t, http.StatusConflict, rec.Code)
	var body ceilingConflictBody
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "ceiling_conflicts_grants", body.Error["code"])
	require.Len(t, body.Conflicts, 1)
	require.Equal(t, agent.ID, body.Conflicts[0].AgentID)
	require.Equal(t, "s389-lock-agent", body.Conflicts[0].AgentName)
	stored, err := store.GetResource(context.Background(), domain.ResRest, res.ID)
	require.NoError(t, err)
	require.Contains(t, string(stored.PolicyCeiling), "POST", "nothing written")

	// Without checkGrants (no ceiling or config change) the update goes on.
	rec = httptest.NewRecorder()
	_, ok = s.storeResourceUpdate(rec, r, &next, false)
	require.True(t, ok)
}
