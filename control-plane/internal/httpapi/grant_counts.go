// S-401 — "Granted to" counts for Settings → Resources.
//
//	GET /registry/{type}?include=grants  each resource adds granted_agents
//	GET /admin/tools?include=grants      each built-in tool adds granted_agents
//
// Both are additive: without include the responses are unchanged.

package httpapi

import (
	"context"
	"net/http"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// includeGrants reports whether the caller asked for grant counts.
func includeGrants(r *http.Request) bool {
	return r.URL.Query().Get("include") == "grants"
}

// registryResourceWithGrants is a registry resource plus the number of
// distinct agents holding a grant on it.
type registryResourceWithGrants struct {
	*domain.RegistryResource
	GrantedAgents int `json:"granted_agents"`
}

// withGrantCounts counts the distinct agents granted each resource.
func (s *Server) withGrantCounts(ctx context.Context, typ domain.ResourceType, resources []*domain.RegistryResource) ([]registryResourceWithGrants, error) {
	out := make([]registryResourceWithGrants, 0, len(resources))
	for _, res := range resources {
		perms, err := s.store.ListPermissionsByResource(ctx, typ, res.ID)
		if err != nil {
			return nil, err
		}
		agents := make(map[string]bool, len(perms))
		for _, p := range perms {
			agents[p.AgentID] = true
		}
		out = append(out, registryResourceWithGrants{RegistryResource: res, GrantedAgents: len(agents)})
	}
	return out, nil
}

// builtinToolAdminViewWithGrants is a built-in tool view plus the number
// of agents holding it.
type builtinToolAdminViewWithGrants struct {
	builtinToolAdminView
	GrantedAgents int `json:"granted_agents"`
}

// builtinGrantCounts counts, per built-in tool name, the agents whose
// canonical granted set holds it.
func (s *Server) builtinGrantCounts(r *http.Request) (map[string]int, error) {
	agents, err := s.store.ListAllAgents(r.Context())
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, agent := range agents {
		granted, err := s.agentCanonicalBuiltinGrants(r, agent.ID)
		if err != nil {
			return nil, err
		}
		for _, name := range granted {
			counts[name]++
		}
	}
	return counts, nil
}
