package httpapi

// S-389: narrowing a resource's policy_ceiling must not leave existing
// grants wider than it. A grant's constraints are checked against the
// ceiling only when the grant is written, and the gateway uses a grant's
// own lists (for example MCP tools_allow) as they are, so a ceiling
// update that existing grants exceed is refused with the list of those
// grants (409 ceiling_conflicts_grants). Grants are never shrunk
// silently: the admin narrows or revokes them first. Grants without
// constraints inherit the ceiling and never conflict. The MCP drift
// rewrite (wildcard deny expansion) does not go through here: names it
// takes out are pending, and the gateway already denies them.

import (
	"context"
	"net/http"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
)

// ceilingGrantConflict is one grant that exceeds a proposed ceiling.
type ceilingGrantConflict struct {
	AgentID    string                  `json:"agent_id"`
	AgentName  string                  `json:"agent_name,omitempty"`
	SquadID    string                  `json:"squad_id,omitempty"`
	GrantID    string                  `json:"grant_id"`
	Violations egresspolicy.Violations `json:"violations"`
}

// ceilingGrantConflicts lists the grants on next (with its proposed
// ceiling and config) whose constraints exceed that ceiling.
func (s *Server) ceilingGrantConflicts(ctx context.Context, next *domain.RegistryResource) ([]ceilingGrantConflict, error) {
	perms, err := s.store.ListPermissionsByResource(ctx, next.Type, next.ID)
	if err != nil {
		return nil, err
	}
	conflicts := []ceilingGrantConflict{}
	for _, p := range perms {
		v := grantConstraintViolations(next, p.Constraints)
		if len(v) == 0 {
			continue
		}
		c := ceilingGrantConflict{AgentID: p.AgentID, GrantID: p.ID, Violations: v}
		if agent, err := s.store.GetAgent(ctx, p.AgentID); err == nil {
			c.AgentName, c.SquadID = agent.Name, agent.SquadID
		}
		conflicts = append(conflicts, c)
	}
	return conflicts, nil
}

// refuseCeilingGrantConflicts answers 409 when existing grants exceed
// next's ceiling, and reports whether the update may go on.
func (s *Server) refuseCeilingGrantConflicts(w http.ResponseWriter, r *http.Request, next *domain.RegistryResource) bool {
	conflicts, err := s.ceilingGrantConflicts(r.Context(), next)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if len(conflicts) == 0 {
		return true
	}
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": map[string]string{
			"code":    "ceiling_conflicts_grants",
			"message": "existing agent grants exceed the new policy ceiling; narrow or revoke them first, then update the ceiling",
		},
		"conflicts": conflicts,
	})
	return false
}

// refuseCeilingGrantConflictsOnUpdate runs the check for a resource
// PATCH that changes the ceiling or the config (the config decides
// browser vs plain MCP validation).
func (s *Server) refuseCeilingGrantConflictsOnUpdate(w http.ResponseWriter, r *http.Request, next *domain.RegistryResource, req *updateRegistryResourceReq) bool {
	if req.PolicyCeiling == nil && req.EndpointConfig == nil {
		return true
	}
	return s.refuseCeilingGrantConflicts(w, r, next)
}
