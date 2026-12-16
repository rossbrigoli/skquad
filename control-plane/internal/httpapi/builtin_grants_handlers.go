package httpapi

// S-390 (ADR-0023): per-agent built-in tool grants.
//
//	GET /api/v1/agents/{agentID}/builtin-grants
//	PUT /api/v1/agents/{agentID}/builtin-grants   (If-Match required)
//
// GET: the squad owner or a platform admin (loadAgentForSettingsRead);
// PUT: the squad owner only (loadOwnedAgent), same as /permissions. The view groups the grantable built-ins (domain.
// BuiltinToolGroups) with each tool's grant and platform flag. The ETag
// covers the agent's canonical granted set; it is sent both as the ETag
// header and as the body field "etag", because the web OIDC proxy does not
// forward response headers other than Content-Type/X-Total-Count. PUT
// replaces the whole granted set and REQUIRES If-Match: a missing header
// is 428 precondition_required, a stale one 412 precondition_failed, so
// two owners' tabs cannot silently overwrite each other.

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type builtinGrantToolView struct {
	Name    string `json:"name"`
	Granted bool   `json:"granted"`
	// Enabled is the platform flag (builtin_tools_config.enabled). A
	// granted tool reaches the runtime only while it is also enabled.
	Enabled bool `json:"enabled"`
}

type builtinGrantGroupView struct {
	Key   string                 `json:"key"`
	Label string                 `json:"label"`
	Tools []builtinGrantToolView `json:"tools"`
}

type builtinGrantsView struct {
	AgentID string                  `json:"agent_id"`
	Groups  []builtinGrantGroupView `json:"groups"`
	// Granted is the canonical granted set (the ETag's input).
	Granted []string `json:"granted"`
	ETag    string   `json:"etag"`
}

// agentCanonicalBuiltinGrants loads the agent's grants, ignoring stored
// names this control plane does not know (never an error).
func (s *Server) agentCanonicalBuiltinGrants(r *http.Request, agentID string) ([]string, error) {
	raw, err := s.store.ListAgentBuiltinGrants(r.Context(), agentID)
	if err != nil {
		return nil, err
	}
	return domain.CanonicalBuiltinGrants(raw), nil
}

// GET /api/v1/agents/{agentID}/builtin-grants
func (s *Server) getAgentBuiltinGrants(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentForSettingsRead(w, r)
	if !ok {
		return
	}
	granted, err := s.agentCanonicalBuiltinGrants(r, agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	s.writeBuiltinGrantsView(w, r, agent.ID, granted)
}

// PUT /api/v1/agents/{agentID}/builtin-grants — body {"tools":[...]}: the
// full granted set. Unknown names and browser are 400; the order of checks
// is auth → If-Match present → body → names → version → write.
func (s *Server) setAgentBuiltinGrants(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if ifMatch == "" || ifMatch == "*" {
		writeError(w, http.StatusPreconditionRequired, "precondition_required",
			"If-Match with the grant set's etag (from GET /builtin-grants) is required; '*' is not accepted")
		return
	}
	var req struct {
		Tools []string `json:"tools"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Tools == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "tools is required (an empty array revokes every built-in)")
		return
	}
	if code, msg := invalidBuiltinGrant(req.Tools); code != "" {
		writeError(w, http.StatusBadRequest, code, msg)
		return
	}

	current, err := s.agentCanonicalBuiltinGrants(r, agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	etag := domain.BuiltinGrantsETag(current)
	if !etagListMatches(ifMatch, etag) {
		writePreconditionFailed(w)
		return
	}
	next := domain.CanonicalBuiltinGrants(req.Tools)
	added, removed := diffBuiltinGrants(current, next)
	if len(added) == 0 && len(removed) == 0 {
		// Nothing to change: no write, no audit entry.
		s.writeBuiltinGrantsView(w, r, agent.ID, current)
		return
	}
	meta := map[string]any{"added": added, "removed": removed, "granted": next}
	if err := s.systemWebConstraintsAudit(r, agent.ID, added, removed, meta); err != nil {
		writeStorageError(w, err)
		return
	}
	metadata, _ := json.Marshal(meta)
	ctx := s.pendingUserAuditCtx(r, "agent_builtin_grants.set", "agent", agent.ID, agent.SquadID, metadata)
	if err := s.store.SetAgentBuiltinGrants(ctx, agent.ID, next, etag, currentUser(r.Context()).ID); err != nil {
		writeBuiltinGrantsSetError(w, err)
		return
	}
	s.writeBuiltinGrantsView(w, r, agent.ID, next)
}

// invalidBuiltinGrant names the first tool that cannot be granted as a
// built-in: an error code and message, or "" when all can.
func invalidBuiltinGrant(tools []string) (code, msg string) {
	for _, name := range tools {
		if name == domain.BuiltinToolBrowser {
			return "builtin_not_grantable", "browser is not a built-in grant; it follows the agent's Web Browser resource grant"
		}
		if !domain.IsGrantableBuiltinTool(name) {
			return "unknown_builtin_tool", "unknown built-in tool: " + name
		}
	}
	return "", ""
}

func writeBuiltinGrantsSetError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrPreconditionFailed):
		writePreconditionFailed(w)
	case errors.Is(err, storage.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "unknown_builtin_tool", "tools contains a name that is not a grantable built-in")
	default:
		writeStorageError(w, err)
	}
}

func writePreconditionFailed(w http.ResponseWriter) {
	writeError(w, http.StatusPreconditionFailed, "precondition_failed",
		"the agent's built-in grants changed since they were read; reload and retry")
}

// etagListMatches reports whether an If-Match header (one tag or a comma
// list, weak or strong) names etag. "*" never matches here: callers reject
// it before.
func etagListMatches(headerValue, etag string) bool {
	return ifNoneMatchMatches(headerValue, etag)
}

// diffBuiltinGrants returns the names granted by next but not current, and
// the reverse, both in canonical order.
func diffBuiltinGrants(current, next []string) (added, removed []string) {
	added, removed = []string{}, []string{}
	for _, n := range next {
		if !slices.Contains(current, n) {
			added = append(added, n)
		}
	}
	for _, n := range current {
		if !slices.Contains(next, n) {
			removed = append(removed, n)
		}
	}
	return added, removed
}

func (s *Server) writeBuiltinGrantsView(w http.ResponseWriter, r *http.Request, agentID string, granted []string) {
	tools, err := s.store.ListBuiltinTools(r.Context())
	if err != nil {
		writeStorageError(w, err)
		return
	}
	enabled := make(map[string]bool, len(tools))
	for _, t := range tools {
		enabled[t.Name] = t.Enabled
	}
	groups := make([]builtinGrantGroupView, 0, len(domain.BuiltinToolGroups))
	for _, g := range domain.BuiltinToolGroups {
		gv := builtinGrantGroupView{Key: g.Key, Label: g.Label, Tools: make([]builtinGrantToolView, 0, len(g.Tools))}
		for _, name := range g.Tools {
			gv.Tools = append(gv.Tools, builtinGrantToolView{
				Name:    name,
				Granted: slices.Contains(granted, name),
				Enabled: enabled[name],
			})
		}
		groups = append(groups, gv)
	}
	etag := domain.BuiltinGrantsETag(granted)
	w.Header().Set("ETag", `"`+etag+`"`)
	w.Header().Set("Cache-Control", "private, no-cache")
	writeJSON(w, http.StatusOK, builtinGrantsView{
		AgentID: agentID,
		Groups:  groups,
		Granted: granted,
		ETag:    etag,
	})
}

// systemWebPermissionsChange describes what a PUT /permissions set does to
// the system-web grant, for its audit metadata (ADR-0023 D6): an explicit
// add grants the web_fetch built-in with it, an explicit drop revokes it
// (the store applies both in the same transaction as the permission set),
// so an owner using the pre-S-390 grant UI keeps a working web switch.
// Returns "" when the set leaves system-web as stored, "granted" or
// "revoked" otherwise. The store re-derives a skewed state either way, so
// an owner is never stuck.
func (s *Server) systemWebPermissionsChange(r *http.Request, agentID string, perms []domain.AgentPermission) (string, error) {
	_, requested := storage.SystemWebRequested(perms)
	current, err := s.store.ListAgentPermissions(r.Context(), agentID)
	if err != nil {
		return "", err
	}
	stored := false
	for _, p := range current {
		if isSystemWebGrant(p.ResourceType, p.ResourceID) {
			stored = true
		}
	}
	switch {
	case requested && !stored:
		return "granted", nil
	case !requested && stored:
		return "revoked", nil
	}
	return "", nil
}

// systemWebConstraintsAudit adds the system-web constraints a built-in
// grant change parks or restores to the audit metadata, so the audit trail
// shows that the owner's narrowing survived the toggle.
func (s *Server) systemWebConstraintsAudit(r *http.Request, agentID string, added, removed []string, meta map[string]any) error {
	switch {
	case slices.Contains(removed, domain.BuiltinToolWebFetch):
		perms, err := s.store.ListAgentPermissions(r.Context(), agentID)
		if err != nil {
			return err
		}
		for _, p := range perms {
			if isSystemWebGrant(p.ResourceType, p.ResourceID) && hasConstraintsJSON(p.Constraints) {
				meta["system_web_constraints_parked"] = p.Constraints
			}
		}
	case slices.Contains(added, domain.BuiltinToolWebFetch):
		parked, err := s.store.ParkedSystemWebConstraints(r.Context(), agentID)
		if err != nil {
			return err
		}
		if parked != nil {
			meta["system_web_constraints_restored"] = parked
		}
	}
	return nil
}

func hasConstraintsJSON(raw json.RawMessage) bool {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return len(strings.TrimSpace(string(raw))) > 0
	}
	return len(obj) > 0
}

const codeSystemWebFollowsWebFetch = "system_web_follows_web_fetch"

func isSystemWebGrant(typ domain.ResourceType, resourceID string) bool {
	return domain.CanonicalResourceType(typ) == domain.ResWeb && resourceID == storage.SystemWebResourceID
}
