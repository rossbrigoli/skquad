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
	"errors"
	"net/http"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// ceilingGrantConflict is one grant that exceeds a proposed ceiling.
type ceilingGrantConflict struct {
	AgentID    string                  `json:"agent_id"`
	AgentName  string                  `json:"agent_name,omitempty"`
	SquadID    string                  `json:"squad_id,omitempty"`
	GrantID    string                  `json:"grant_id"`
	Violations egresspolicy.Violations `json:"violations"`
}

// storeResourceUpdate writes a resource update. With checkGrants (the
// ceiling or the config changed) the store re-checks every grant under
// the resource row lock, which closes the gap between the check below
// and the write: a grant written in between is caught there (S-389).
// The request's context carries the pending audit entries.
func (s *Server) storeResourceUpdate(w http.ResponseWriter, r *http.Request, resource *domain.RegistryResource, checkGrants bool) (*domain.RegistryResource, bool) {
	update := s.store.UpdateResource
	if checkGrants {
		update = s.store.UpdateResourceCheckingGrants
	}
	updated, err := update(r.Context(), resource)
	var conflictsErr *storage.CeilingConflictsError
	switch {
	case errors.As(err, &conflictsErr):
		s.writeCeilingConflicts(w, r.Context(), conflictsErr.Conflicts)
		return nil, false
	case err != nil:
		writeStorageError(w, err)
		return nil, false
	}
	return updated, true
}

// writeCeilingConflicts answers 409 ceiling_conflicts_grants with the
// grants named, as the pre-check does.
func (s *Server) writeCeilingConflicts(w http.ResponseWriter, ctx context.Context, found []storage.CeilingGrantConflict) {
	conflicts := make([]ceilingGrantConflict, 0, len(found))
	for _, f := range found {
		conflicts = append(conflicts, s.describeCeilingConflict(ctx, f.AgentID, f.GrantID, f.Violations))
	}
	writeCeilingConflictsResponse(w, conflicts)
}

// describeCeilingConflict adds the agent's name and squad, when the
// agent can still be read.
func (s *Server) describeCeilingConflict(ctx context.Context, agentID, grantID string, v egresspolicy.Violations) ceilingGrantConflict {
	c := ceilingGrantConflict{AgentID: agentID, GrantID: grantID, Violations: v}
	if agent, err := s.store.GetAgent(ctx, agentID); err == nil {
		c.AgentName, c.SquadID = agent.Name, agent.SquadID
	}
	return c
}

func writeCeilingConflictsResponse(w http.ResponseWriter, conflicts []ceilingGrantConflict) {
	writeJSON(w, http.StatusConflict, map[string]any{
		"error": map[string]string{
			"code":    "ceiling_conflicts_grants",
			"message": "existing agent grants exceed the new policy ceiling; narrow or revoke them first, then update the ceiling",
		},
		"conflicts": conflicts,
	})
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
		if v := grantConstraintViolations(next, p.Constraints); len(v) > 0 {
			conflicts = append(conflicts, s.describeCeilingConflict(ctx, p.AgentID, p.ID, v))
		}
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
	writeCeilingConflictsResponse(w, conflicts)
	return false
}

// refuseCeilingGrantConflictsOnUpdate runs the check for a resource
// PATCH that changes the ceiling or the config (the config decides
// browser vs plain MCP validation).
func (s *Server) refuseCeilingGrantConflictsOnUpdate(w http.ResponseWriter, r *http.Request, next *domain.RegistryResource, req *updateRegistryResourceReq) bool {
	if !req.touchesGrantLimits() {
		return true
	}
	return s.refuseCeilingGrantConflicts(w, r, next)
}

// touchesGrantLimits reports whether a resource PATCH changes what grants
// are checked against: the ceiling, or the config (browser or plain).
func (req *updateRegistryResourceReq) touchesGrantLimits() bool {
	return req.PolicyCeiling != nil || req.EndpointConfig != nil
}

// refuseCeilingConflictsThenApplyOwner runs the ceiling pre-check, then a
// requested owner change, for a resource PATCH; false when answered.
func (s *Server) refuseCeilingConflictsThenApplyOwner(w http.ResponseWriter, r *http.Request, next *domain.RegistryResource, req *updateRegistryResourceReq) bool {
	if !s.refuseCeilingGrantConflictsOnUpdate(w, r, next, req) {
		return false
	}
	return req.OwnerUserID == nil || s.applyUpdateOwner(w, r, next, *req.OwnerUserID)
}
