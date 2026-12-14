package httpapi

// S-389: a ceiling update that existing grants exceed is refused with
// the list of those grants; nothing is written and no grant is shrunk.

import (
	"context"
	"encoding/json"
	"net/http"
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
	require.NoError(t, store.SetAgentPermissions(context.Background(), agentID, []domain.AgentPermission{p}))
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
