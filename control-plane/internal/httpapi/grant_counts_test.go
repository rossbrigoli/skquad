// S-401: grant counts on the registry and built-in tool lists.

package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

func TestRegistryListIncludesGrantCounts(t *testing.T) {
	t.Parallel()
	handler, store := newAIModelHarness(t)
	ctx := context.Background()

	var squad domain.Squad
	doJSONAuth(t, handler, authAlice, http.MethodPost, "/api/v1/squads", map[string]any{"name": "Grant Squad"}, http.StatusCreated, &squad)
	agentIDs := make([]string, 0, 2)
	for _, name := range []string{"one", "two"} {
		var agent domain.Agent
		doJSONAuth(t, handler, authAlice, http.MethodPost, pathSquadsPrefix+squad.ID+"/agents", map[string]any{"name": name}, http.StatusCreated, &agent)
		agentIDs = append(agentIDs, agent.ID)
	}
	granted := seedRegistryResource(t, store, domain.ResRest, "granted api", "", true)
	idle := seedRegistryResource(t, store, domain.ResRest, "idle api", "", true)
	for _, id := range agentIDs {
		require.NoError(t, store.GrantAgentPermission(ctx, &domain.AgentPermission{AgentID: id, ResourceType: domain.ResRest, ResourceID: granted.ID, GrantedBy: "admin"}))
	}

	var listed []struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		GrantedAgents *int   `json:"granted_agents"`
	}
	doJSONAuth(t, handler, authAdmin, http.MethodGet, "/api/v1/registry/apis?include=grants", nil, http.StatusOK, &listed)
	counts := map[string]int{}
	for _, r := range listed {
		require.NotNil(t, r.GrantedAgents, "granted_agents is always present with include=grants")
		counts[r.ID] = *r.GrantedAgents
	}
	require.Equal(t, 2, counts[granted.ID])
	require.Equal(t, 0, counts[idle.ID])

	var plain []map[string]any
	doJSONAuth(t, handler, authAdmin, http.MethodGet, "/api/v1/registry/apis", nil, http.StatusOK, &plain)
	require.Len(t, plain, 2)
	for _, r := range plain {
		require.NotContains(t, r, "granted_agents")
		require.Contains(t, r, "name", "the embedded resource fields are unchanged")
	}

	// Built-in tools: count agents whose granted set holds each tool.
	current, err := store.ListAgentBuiltinGrants(ctx, agentIDs[0])
	require.NoError(t, err)
	etag := domain.BuiltinGrantsETag(domain.CanonicalBuiltinGrants(current))
	require.NoError(t, store.SetAgentBuiltinGrants(ctx, agentIDs[0], []string{"web_fetch"}, etag, "admin"))
	current, err = store.ListAgentBuiltinGrants(ctx, agentIDs[1])
	require.NoError(t, err)
	etag = domain.BuiltinGrantsETag(domain.CanonicalBuiltinGrants(current))
	require.NoError(t, store.SetAgentBuiltinGrants(ctx, agentIDs[1], []string{"web_fetch", "exec"}, etag, "admin"))

	var tools struct {
		Tools []struct {
			Name          string `json:"name"`
			GrantedAgents *int   `json:"granted_agents"`
		} `json:"tools"`
	}
	doJSONAuth(t, handler, authAdmin, http.MethodGet, "/api/v1/admin/tools?include=grants", nil, http.StatusOK, &tools)
	byName := map[string]int{}
	for _, tool := range tools.Tools {
		require.NotNil(t, tool.GrantedAgents)
		byName[tool.Name] = *tool.GrantedAgents
	}
	require.Equal(t, 2, byName["web_fetch"])
	require.Equal(t, 1, byName["exec"])
}
