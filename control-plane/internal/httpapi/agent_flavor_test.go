package httpapi

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/config"
	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// S-294: agents carry a flavor NAME (never an image). Create/update
// validate it against the configured flavor map (base is always valid);
// the CR writer resolves the image. Unknown flavors are 400, absent
// flavors default to base, and GET /agent-flavors advertises the set.

func flavorTestConfig() *config.Config {
	cfg := testConfig()
	cfg.AgentImage = "ghcr.io/rossbrigoli/skquad-agent-runtime:0.1.0"
	cfg.AgentFlavors = map[string]string{
		"node-dev": "ghcr.io/rossbrigoli/skquad-agent-node-dev@sha256:aaaa",
		"full-dev": "ghcr.io/rossbrigoli/skquad-agent-full-dev@sha256:bbbb",
	}
	return cfg
}

func TestAgentCreateFlavorDefaultsToBase(t *testing.T) {
	t.Parallel()
	handler := New(flavorTestConfig(), storage.NewMemoryStore())
	_, agent := createSquadAndAgent(t, handler, "", "S294 Squad", "s294-default")
	require.Equal(t, domain.DefaultAgentFlavor, agent.Flavor)
}

func TestAgentCreateWithKnownFlavor(t *testing.T) {
	t.Parallel()
	handler := New(flavorTestConfig(), storage.NewMemoryStore())
	squad, _ := createSquadAndAgent(t, handler, "", "S294 Squad", "s294-seed")

	var agent domain.Agent
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name":   "s294-node",
		"flavor": "node-dev",
	}, http.StatusCreated, &agent)
	require.Equal(t, "node-dev", agent.Flavor)

	var fetched domain.Agent
	doJSON(t, handler, http.MethodGet, pathAgentsPrefix+agent.ID, nil, http.StatusOK, &fetched)
	require.Equal(t, "node-dev", fetched.Flavor)
}

func TestAgentCreateUnknownFlavorRejected(t *testing.T) {
	t.Parallel()
	handler := New(flavorTestConfig(), storage.NewMemoryStore())
	var squad domain.Squad
	doJSON(t, handler, http.MethodPost, pathSquads, map[string]any{"name": "S294 Bad"}, http.StatusCreated, &squad)

	var errBody map[string]map[string]string
	doJSON(t, handler, http.MethodPost, pathSquadsPrefix+squad.ID+pathAgents, map[string]any{
		"name":   "s294-evil",
		"flavor": "ghcr.io/evil/anything",
	}, http.StatusBadRequest, &errBody)
	require.Equal(t, "bad_request", errBody["error"]["code"])
	require.Contains(t, errBody["error"]["message"], "unknown flavor")
}

func TestAgentUpdateFlavorSwitchAndReset(t *testing.T) {
	t.Parallel()
	handler := New(flavorTestConfig(), storage.NewMemoryStore())
	_, agent := createSquadAndAgent(t, handler, "", "S294 Squad U", "s294-update")
	path := pathAgentsPrefix + agent.ID

	var patched domain.Agent
	doJSON(t, handler, http.MethodPatch, path, map[string]any{"flavor": "full-dev"}, http.StatusOK, &patched)
	require.Equal(t, "full-dev", patched.Flavor)

	// Absent field leaves the flavor unchanged.
	var untouched domain.Agent
	doJSON(t, handler, http.MethodPatch, path, map[string]any{"role": "keeper"}, http.StatusOK, &untouched)
	require.Equal(t, "full-dev", untouched.Flavor)

	// Empty string resets to the default flavor.
	var reset domain.Agent
	doJSON(t, handler, http.MethodPatch, path, map[string]any{"flavor": ""}, http.StatusOK, &reset)
	require.Equal(t, domain.DefaultAgentFlavor, reset.Flavor)

	// Unknown flavor is rejected.
	var errBody map[string]map[string]string
	doJSON(t, handler, http.MethodPatch, path, map[string]any{"flavor": "rootkit-dev"}, http.StatusBadRequest, &errBody)
	require.Equal(t, "bad_request", errBody["error"]["code"])
}

func TestAgentFlavorsEndpoint(t *testing.T) {
	t.Parallel()
	handler := New(flavorTestConfig(), storage.NewMemoryStore())

	var resp struct {
		Flavors []struct {
			Name    string `json:"name"`
			Image   string `json:"image"`
			Default bool   `json:"default"`
		} `json:"flavors"`
	}
	doJSON(t, handler, http.MethodGet, "/api/v1/agent-flavors", nil, http.StatusOK, &resp)
	require.Len(t, resp.Flavors, 3)
	require.Equal(t, domain.DefaultAgentFlavor, resp.Flavors[0].Name)
	require.True(t, resp.Flavors[0].Default)
	require.Equal(t, flavorTestConfig().AgentImage, resp.Flavors[0].Image)
	// Sorted after base: full-dev, node-dev.
	require.Equal(t, "full-dev", resp.Flavors[1].Name)
	require.Equal(t, "node-dev", resp.Flavors[2].Name)
	require.False(t, resp.Flavors[2].Default)
}
