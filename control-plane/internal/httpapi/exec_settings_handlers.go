package httpapi

// S-457 (ADR-0028): per-agent exec tier and command allowlist.
//
//	GET /api/v1/agents/{agentID}/exec-settings
//	PUT /api/v1/agents/{agentID}/exec-settings   (If-Match required)
//
// GET: the squad owner or a platform admin (loadAgentForSettingsRead);
// PUT: the squad owner only (loadOwnedAgent), like /builtin-grants. The view carries
// the agent's own tier and list, the platform floor (the exec policy's
// minTier) and the effective tier the runtime enforces. The ETag covers
// the agent's canonical settings and is sent as the header and the body
// field "etag" (the web OIDC proxy drops other response headers). PUT
// refuses a tier below the platform floor; validation warnings (an
// interpreter on the list, an empty list at medium or high) do not block
// the write and come back in "warnings".
//
// The runtime receives the effective tier and the list in the exec entry
// of GET /agents/me/tools (policy keys "tier" and "allowedCommands").
// Runtimes before ADR-0028 PR 2 ignore both keys and keep tier low
// behaviour, so the UI must not present a medium or high agent as
// protected until its runtime reports the tier (ADR-0028 Consequences).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type execSettingsView struct {
	AgentID         string   `json:"agent_id"`
	Tier            string   `json:"tier"`
	AllowedCommands []string `json:"allowed_commands"`
	// MinTier is the platform floor ("" when the admin set none).
	MinTier string `json:"min_tier"`
	// EffectiveTier is what the runtime enforces: Tier raised to MinTier.
	EffectiveTier string `json:"effective_tier"`
	// ExecGranted reports whether the agent holds the exec built-in
	// grant. Settings apply only while it does; they are kept when it
	// does not.
	ExecGranted bool     `json:"exec_granted"`
	Warnings    []string `json:"warnings"`
	ETag        string   `json:"etag"`
}

// execMinTier reads the platform floor from the exec policy; "" when the
// tool has no config row, no policy or no minTier.
func (s *Server) execMinTier(r *http.Request) (string, error) {
	return s.execMinTierCtx(r.Context())
}

// execMinTierCtx is execMinTier for callers without a request.
func (s *Server) execMinTierCtx(ctx context.Context) (string, error) {
	cfg, err := s.store.GetBuiltinTool(ctx, domain.BuiltinToolExec)
	if errors.Is(err, storage.ErrNotFound) || (err == nil && cfg == nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return minTierOf(cfg.Policy), nil
}

func minTierOf(policy json.RawMessage) string {
	var p struct {
		MinTier string `json:"minTier"`
	}
	if len(policy) == 0 || json.Unmarshal(policy, &p) != nil || !domain.IsExecTier(p.MinTier) {
		return ""
	}
	return p.MinTier
}

// GET /api/v1/agents/{agentID}/exec-settings
func (s *Server) getAgentExecSettings(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentForSettingsRead(w, r)
	if !ok {
		return
	}
	settings, err := s.store.GetAgentExecSettings(r.Context(), agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	s.writeExecSettingsView(w, r, agent.ID, settings, nil)
}

// PUT /api/v1/agents/{agentID}/exec-settings — body {"tier": ...,
// "allowed_commands": [...]}, the whole settings. Order of checks: auth →
// If-Match present → body → validation → floor → version → write.
func (s *Server) setAgentExecSettings(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadOwnedAgent(w, r)
	if !ok {
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if ifMatch == "" || ifMatch == "*" {
		writeError(w, http.StatusPreconditionRequired, "precondition_required",
			"If-Match with the exec settings' etag (from GET /exec-settings) is required; '*' is not accepted")
		return
	}
	var req struct {
		Tier            string   `json:"tier"`
		AllowedCommands []string `json:"allowed_commands"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.AllowedCommands == nil {
		req.AllowedCommands = []string{}
	}
	next, warnings, ok := s.validExecSettingsRequest(w, r, req.Tier, req.AllowedCommands)
	if !ok {
		return
	}
	current, err := s.store.GetAgentExecSettings(r.Context(), agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	etag := domain.ExecSettingsETag(current)
	if !etagListMatches(ifMatch, etag) {
		writeExecSettingsPreconditionFailed(w)
		return
	}
	if domain.ExecSettingsETag(next) == etag {
		// Nothing to change: no write, no audit entry.
		s.writeExecSettingsView(w, r, agent.ID, current, warnings)
		return
	}
	added, removed := diffExecCommands(current.AllowedCommands, next.AllowedCommands)
	metadata, _ := json.Marshal(map[string]any{
		"tier_before": current.Tier, "tier": next.Tier,
		"added": added, "removed": removed, "allowed_commands": next.AllowedCommands,
		"warnings": len(warnings),
	})
	ctx := s.pendingUserAuditCtx(r, "agent_exec_settings.set", "agent", agent.ID, agent.SquadID, metadata)
	if err := s.store.SetAgentExecSettings(ctx, agent.ID, next, etag, currentUser(r.Context()).ID); err != nil {
		if errors.Is(err, storage.ErrPreconditionFailed) {
			writeExecSettingsPreconditionFailed(w)
			return
		}
		writeStorageError(w, err)
		return
	}
	s.writeExecSettingsView(w, r, agent.ID, next, warnings)
}

// validExecSettingsRequest canonicalises and validates a PUT body and
// checks it against the platform floor. It writes the error response and
// returns ok=false when the request is refused.
func (s *Server) validExecSettingsRequest(w http.ResponseWriter, r *http.Request, tier string, commands []string) (domain.ExecSettings, []string, bool) {
	// Canonicalise the list but keep the submitted tier: an unknown tier
	// is an error here, not "low".
	next := domain.CanonicalExecSettings(domain.ExecSettings{Tier: tier, AllowedCommands: commands})
	next.Tier = tier
	errs, warnings := domain.ValidateExecSettings(next)
	if len(errs) > 0 {
		writeError(w, http.StatusBadRequest, "invalid_exec_settings", strings.Join(errs, "; "))
		return domain.ExecSettings{}, nil, false
	}
	floor, err := s.execMinTier(r)
	if err != nil {
		writeStorageError(w, err)
		return domain.ExecSettings{}, nil, false
	}
	if domain.ExecTierBelow(next.Tier, floor) {
		writeError(w, http.StatusBadRequest, "below_platform_min_tier",
			"the platform requires exec tier "+floor+" or higher for every agent")
		return domain.ExecSettings{}, nil, false
	}
	return next, warnings, true
}

func writeExecSettingsPreconditionFailed(w http.ResponseWriter) {
	writeError(w, http.StatusPreconditionFailed, "precondition_failed",
		"the agent's exec settings changed since they were read; reload and retry")
}

// diffExecCommands returns the commands in next but not current, and the
// reverse, in list order.
func diffExecCommands(current, next []string) (added, removed []string) {
	added, removed = []string{}, []string{}
	for _, c := range next {
		if !slices.Contains(current, c) {
			added = append(added, c)
		}
	}
	for _, c := range current {
		if !slices.Contains(next, c) {
			removed = append(removed, c)
		}
	}
	return added, removed
}

func (s *Server) writeExecSettingsView(w http.ResponseWriter, r *http.Request, agentID string, settings domain.ExecSettings, warnings []string) {
	floor, err := s.execMinTier(r)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	granted, err := s.store.AgentHoldsBuiltinGrant(r.Context(), agentID, domain.BuiltinToolExec)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	settings = domain.CanonicalExecSettings(settings)
	if warnings == nil {
		_, warnings = domain.ValidateExecSettings(settings)
	}
	if warnings == nil {
		warnings = []string{}
	}
	etag := domain.ExecSettingsETag(settings)
	w.Header().Set("ETag", `"`+etag+`"`)
	writeJSON(w, http.StatusOK, execSettingsView{
		AgentID:         agentID,
		Tier:            settings.Tier,
		AllowedCommands: settings.AllowedCommands,
		MinTier:         floor,
		EffectiveTier:   domain.EffectiveExecTier(settings.Tier, floor),
		ExecGranted:     granted,
		Warnings:        warnings,
		ETag:            etag,
	})
}

// execRuntimePolicy adds the agent's effective tier and allowlist to the
// exec policy sent to the runtime (GET /agents/me/tools). The platform
// policy's own keys stay; minTier is dropped (the runtime gets the
// effective tier, never the floor to compute it).
func execRuntimePolicy(policy json.RawMessage, settings domain.ExecSettings) (json.RawMessage, error) {
	merged := map[string]any{}
	if len(policy) > 0 {
		if err := json.Unmarshal(policy, &merged); err != nil {
			return nil, err
		}
	}
	floor := minTierOf(policy)
	delete(merged, "minTier")
	settings = domain.CanonicalExecSettings(settings)
	merged["tier"] = domain.EffectiveExecTier(settings.Tier, floor)
	merged["allowedCommands"] = settings.AllowedCommands
	return json.Marshal(merged)
}
