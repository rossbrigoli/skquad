package httpapi

// ADR-0028 D3 (S-457): the owner's approval for an exec command at tier
// high. The runtime of an agent at effective tier high asks before it
// runs a command that is not on the agent's allowed list:
//
//	POST /api/v1/agents/me/exec/confirmations          {argv, program}
//	POST /api/v1/agents/me/exec/confirmations/{id}/consume {argv}
//
// The ask answers, in this order: a live standing grant that covers the
// argv ({mode: auto}); an approved_once row for the same argv that is
// unconsumed and inside its TTL ({mode: approved}, so an agent that gave
// up waiting and retries uses the owner's answer instead of asking
// again); otherwise a pending confirmation, created or reused
// ({mode: pending}).
//
// Confirmations and standing grants hang off the system-exec resource
// (migration 0090). Unlike other TG-8 confirmations, the decider is the
// owner of the agent's squad, not a resource owner, and platform_admin
// does not decide (the same owner-only rule as PUT /exec-settings).
// Standing grants carry their scope in the tool string
// (domain.ExecStandingTool): the exact argv by default, or argv0 plus its
// first argument when the owner chooses.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// execPendingCap is how many pending exec confirmations one agent may have
// (ADR-0028 D3, flooding). A further ask is refused with 429 unless it
// matches one of them (identical pending argv is reused, not counted).
const execPendingCap = 10

var (
	errExecTierNotHigh = errors.New("exec confirmation: agent's effective exec tier is not high")
	errExecNoDecider   = errors.New("exec confirmation: the agent's squad has no owner who can decide")
	errExecPendingCap  = errors.New("exec confirmation: too many pending confirmations")
)

type execConfirmRequest struct {
	Argv    []string `json:"argv"`
	Program string   `json:"program"`
}

// execEffectiveTier is the agent's exec tier raised to the platform floor,
// as the runtime gets it on GET /agents/me/tools.
func (s *Server) execEffectiveTier(ctx context.Context, agentID string) (string, error) {
	settings, err := s.store.GetAgentExecSettings(ctx, agentID)
	if err != nil {
		return "", err
	}
	floor, err := s.execMinTierCtx(ctx)
	if err != nil {
		return "", err
	}
	return domain.EffectiveExecTier(domain.CanonicalExecSettings(settings).Tier, floor), nil
}

// execSquadOwner is the user who decides the agent's exec confirmations:
// the owner of its squad, who must still exist (Sherlock's review, flag D).
func (s *Server) execSquadOwner(ctx context.Context, agent *domain.Agent) (string, error) {
	squad, err := s.store.GetSquad(ctx, agent.SquadID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return "", errExecNoDecider
		}
		return "", err
	}
	if strings.TrimSpace(squad.OwnerID) == "" {
		return "", errExecNoDecider
	}
	if _, err := s.store.GetUser(ctx, squad.OwnerID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return "", errExecNoDecider
		}
		return "", err
	}
	return squad.OwnerID, nil
}

// execConfirmDisplay is the owner-facing text: the shell-quoted argv and
// the program the runtime resolved it to.
func execConfirmDisplay(argv []string, program string) string {
	return normalizeConfirmationDisplay(fmt.Sprintf("Run: %s\nProgram: %s", domain.ShellJoin(argv), program))
}

// requestExecConfirmation runs the ask for one argv.
func (s *Server) requestExecConfirmation(ctx context.Context, agent *domain.Agent, argv []string, program string) (*ConfirmationCheckResult, error) {
	tier, err := s.execEffectiveTier(ctx, agent.ID)
	if err != nil {
		return nil, err
	}
	if tier != domain.ExecTierHigh {
		return nil, errExecTierNotHigh
	}
	owner, err := s.execSquadOwner(ctx, agent)
	if err != nil {
		return nil, err
	}
	now := s.confirmationTime()
	if grant, err := s.liveExecStandingGrant(ctx, agent.ID, argv); err != nil {
		return nil, err
	} else if grant != nil {
		s.auditConfirmation(ctx, "system", uuid.Nil.String(), "confirmation.standing_match", storage.SystemExecResourceID, map[string]any{
			"agent_id": agent.ID, "tool": truncateAuditField(grant.Tool), "matched_standing_grant": grant.ID,
		})
		return &ConfirmationCheckResult{Mode: "auto", MatchedStandingGrantID: grant.ID}, nil
	}
	hash := domain.ExecArgsHash(argv)
	if id, err := s.reusableExecApproval(ctx, agent.ID, hash); err != nil || id != "" {
		if err != nil {
			return nil, err
		}
		return &ConfirmationCheckResult{Mode: "approved", ConfirmationID: id}, nil
	}
	if err := s.checkExecPendingCap(ctx, agent.ID, hash); err != nil {
		return nil, err
	}
	resource, err := s.store.GetResourceByID(ctx, storage.SystemExecResourceID)
	if err != nil {
		return nil, confirmationLookupError(err)
	}
	row, outcome, err := s.store.CreateOrReusePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID:  storage.SystemExecResourceID,
		AgentID:     agent.ID,
		Tool:        domain.ExecConfirmTool(argv),
		ArgsHash:    hash,
		State:       domain.ConfirmationPending,
		RequestedBy: owner,
		Display:     execConfirmDisplay(argv, program),
		ExecArgv:    argv,
	}, now.Add(-confirmationPendingFresh), now.Add(-confirmationRenotifyAfter))
	if err != nil {
		return nil, err
	}
	if outcome != storage.ConfirmationCreated {
		s.auditConfirmation(ctx, "system", uuid.Nil.String(), "confirmation.deduplicated", storage.SystemExecResourceID, map[string]any{
			"confirmation_id": row.ID, "agent_id": agent.ID, "tool": truncateAuditField(row.Tool),
		})
	}
	if outcome == storage.ConfirmationCreated || outcome == storage.ConfirmationReclaimed {
		row = s.notifyConfirmationOwner(ctx, resource, row, agent)
	}
	return &ConfirmationCheckResult{Mode: "pending", ConfirmationID: row.ID}, nil
}

// liveExecStandingGrant is a live standing grant covering argv (exact
// scope first, then family), or nil.
func (s *Server) liveExecStandingGrant(ctx context.Context, agentID string, argv []string) (*domain.StandingGrant, error) {
	now := s.confirmationTime()
	for _, tool := range domain.ExecStandingTools(argv) {
		grant, err := s.store.FindLiveStandingGrant(ctx, storage.SystemExecResourceID, agentID, tool, now)
		if err == nil {
			return grant, nil
		}
		if !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
	}
	return nil, nil
}

// reusableExecApproval is the id of an approved_once confirmation for the
// same agent and argv that is unconsumed and inside its TTL (counted from
// the approval), or "".
func (s *Server) reusableExecApproval(ctx context.Context, agentID, hash string) (string, error) {
	rows, err := s.store.ListPendingConfirmations(ctx, storage.ConfirmationFilter{
		ResourceID: storage.SystemExecResourceID, AgentID: agentID, ArgsHash: hash,
		State: string(domain.ConfirmationApprovedOnce),
	})
	if err != nil {
		return "", err
	}
	now := s.confirmationTime()
	for _, c := range rows {
		if c.ConsumedAt == nil && c.ApprovedAt != nil && now.Sub(*c.ApprovedAt) <= confirmationOnceTTL {
			return c.ID, nil
		}
	}
	return "", nil
}

// checkExecPendingCap refuses a new ask once the agent has execPendingCap
// fresh pending exec confirmations, unless one of them is for this argv
// (that one is reused). A refusal is audited.
func (s *Server) checkExecPendingCap(ctx context.Context, agentID, hash string) error {
	rows, err := s.store.ListPendingConfirmations(ctx, storage.ConfirmationFilter{
		ResourceID: storage.SystemExecResourceID, AgentID: agentID, State: string(domain.ConfirmationPending),
	})
	if err != nil {
		return err
	}
	fresh := 0
	freshSince := s.confirmationTime().Add(-confirmationPendingFresh)
	for _, c := range rows {
		if c.ArgsHash == hash {
			return nil
		}
		if c.CreatedAt.After(freshSince) {
			fresh++
		}
	}
	if fresh < execPendingCap {
		return nil
	}
	s.auditConfirmationDenied(ctx, storage.SystemExecResourceID, agentID, domain.ExecConfirmToolPrefix, "pending_cap",
		map[string]any{"pending": fresh, "cap": execPendingCap})
	return errExecPendingCap
}

// consumeExecConfirmation releases (or refuses) the agent's own exec
// confirmation for argv. Liveness for an approval is that the agent still
// holds exec (the route's gate) and is still at effective tier high; a
// standing approval must still be covered by a live grant.
func (s *Server) consumeExecConfirmation(ctx context.Context, agentID, confID string, argv []string) (*ConfirmationConsumeResult, error) {
	conf, err := s.store.GetPendingConfirmation(ctx, confID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, errConfirmationNotFound
		}
		return nil, err
	}
	if conf.ResourceID != storage.SystemExecResourceID || conf.AgentID != agentID {
		return nil, errConfirmationNotFound
	}
	if conf.ArgsHash != domain.ExecArgsHash(argv) {
		return &ConfirmationConsumeResult{Allowed: false, Reason: "args_hash_mismatch"}, nil
	}
	if refused, err := s.execApprovalTierRefusal(ctx, conf); refused != nil || err != nil {
		return refused, err
	}
	switch conf.State {
	case domain.ConfirmationApprovedOnce:
		return s.consumeApprovedOnce(ctx, conf, s.confirmationTime())
	case domain.ConfirmationApprovedStanding:
		grant, err := s.liveExecStandingGrant(ctx, agentID, argv)
		if err != nil {
			return nil, err
		}
		if grant == nil {
			return &ConfirmationConsumeResult{Allowed: false, Reason: "standing_grant_not_live"}, nil
		}
		return &ConfirmationConsumeResult{Allowed: true, Mode: "standing", MatchedStandingGrantID: grant.ID}, nil
	}
	return confirmationUnapprovedOutcome(conf), nil
}

// execApprovalTierRefusal refuses an approved confirmation once the agent
// is no longer at effective tier high (the approval stays unclaimed), or
// returns nil.
func (s *Server) execApprovalTierRefusal(ctx context.Context, conf *domain.PendingConfirmation) (*ConfirmationConsumeResult, error) {
	if conf.State != domain.ConfirmationApprovedOnce && conf.State != domain.ConfirmationApprovedStanding {
		return nil, nil
	}
	tier, err := s.execEffectiveTier(ctx, conf.AgentID)
	if err != nil || tier == domain.ExecTierHigh {
		return nil, err
	}
	s.auditConfirmationDenied(ctx, conf.ResourceID, conf.AgentID, conf.Tool, "exec_tier_changed",
		map[string]any{"confirmation_id": conf.ID, "tier": tier})
	return &ConfirmationConsumeResult{Allowed: false, Reason: "exec_tier_changed"}, nil
}

// confirmationUnapprovedOutcome answers a consume of a denied, expired or
// pending confirmation.
func confirmationUnapprovedOutcome(conf *domain.PendingConfirmation) *ConfirmationConsumeResult {
	switch conf.State {
	case domain.ConfirmationDenied:
		reason := "denied_by_owner"
		if conf.DeniedReason != "" {
			reason = "denied_by_owner: " + conf.DeniedReason
		}
		return &ConfirmationConsumeResult{Allowed: false, Reason: reason}
	case domain.ConfirmationExpired:
		return &ConfirmationConsumeResult{Allowed: false, Reason: "confirmation_expired"}
	default: // pending
		return &ConfirmationConsumeResult{Allowed: false, Reason: "confirmation_pending"}
	}
}

// confirmationAuthority says whether caller may decide a confirmation of
// agentID on resource. system-exec: only the owner of the agent's squad,
// read now. An owner change between the ask and the decision leaves the
// row in the old owner's list while this check refuses them, so it
// expires; do not loosen this check to "fix" that (Sherlock's review,
// flag D). Every other resource: its owner attribute or platform_admin.
func (s *Server) confirmationAuthority(ctx context.Context, caller *domain.User, resource *domain.RegistryResource, agentID string) error {
	if resource.ID != storage.SystemExecResourceID {
		return requireConfirmationAuthority(caller, resource)
	}
	if caller == nil {
		return errConfirmationForbidden
	}
	agent, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return errConfirmationForbidden
		}
		return err
	}
	owner, err := s.execSquadOwner(ctx, agent)
	if err != nil {
		if errors.Is(err, errExecNoDecider) {
			return errConfirmationForbidden
		}
		return err
	}
	if caller.ID != owner {
		return errConfirmationForbidden
	}
	return nil
}

// standingGrantTool is the tool a standing approval of conf records: the
// confirmation's own tool, or for an exec confirmation the scope the owner
// chose (exact by default). A scope on a non-exec confirmation, or one not
// offered for this argv, is errInvalidStandingScope.
func standingGrantTool(conf *domain.PendingConfirmation, scope string) (string, error) {
	if conf.ResourceID != storage.SystemExecResourceID {
		if scope != "" {
			return "", errInvalidStandingScope
		}
		return conf.Tool, nil
	}
	tool, ok := domain.ExecStandingTool(conf.ExecArgv, scope)
	if !ok {
		return "", errInvalidStandingScope
	}
	return tool, nil
}

var errInvalidStandingScope = errors.New("confirmation: scope is not offered for this confirmation")

func execScopeOrDefault(scope string) string {
	if scope == "" {
		return domain.ExecScopeExact
	}
	return scope
}

// ── Handlers ─────────────────────────────────────────────────────────────

// POST /api/v1/agents/me/exec/confirmations {argv, program}
func (s *Server) requestMyExecConfirmation(w http.ResponseWriter, r *http.Request) {
	var req execConfirmRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := domain.ValidateExecArgv(req.Argv); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_exec_argv", err.Error())
		return
	}
	if err := domain.ValidateExecProgram(req.Program); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_exec_argv", err.Error())
		return
	}
	agent := currentAgent(r.Context()).Agent
	res, err := s.requestExecConfirmation(r.Context(), agent, req.Argv, req.Program)
	if err != nil {
		writeExecConfirmationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// POST /api/v1/agents/me/exec/confirmations/{confID}/consume {argv}
func (s *Server) consumeMyExecConfirmation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Argv []string `json:"argv"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := domain.ValidateExecArgv(req.Argv); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_exec_argv", err.Error())
		return
	}
	agent := currentAgent(r.Context()).Agent
	res, err := s.consumeExecConfirmation(r.Context(), agent.ID, chi.URLParam(r, "confID"), req.Argv)
	if err != nil {
		writeExecConfirmationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeExecConfirmationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errExecTierNotHigh):
		writeError(w, http.StatusConflict, "exec_tier_not_high", "this agent's exec tier is not high: commands off its allowed list are refused, not sent for approval")
	case errors.Is(err, errExecNoDecider):
		writeError(w, http.StatusConflict, "no_decider", "the agent's squad has no owner who can approve commands")
	case errors.Is(err, errExecPendingCap):
		writeError(w, http.StatusTooManyRequests, "too_many_pending", fmt.Sprintf("this agent already has %d commands waiting for the owner's approval", execPendingCap))
	default:
		writeConfirmationError(w, err)
	}
}
