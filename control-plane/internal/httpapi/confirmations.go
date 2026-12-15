// TG-8 slice C: confirmation gates + standing grants
// (docs/tg8-grant-approvals-spec.md §C).
//
// Flow: a gated tool call hits POST /internal/v1/confirmation/check.
// Standing grants are consulted FIRST (spec: auto-approve path checks
// standing_grants first and logs the matched id); a live match answers
// `auto` without paging the owner. Otherwise a pending_confirmation row +
// owner action_required inbox message are created (slice B's inbox
// pattern reused, not forked). The owner's decision — deny / approve
// once (15-min TTL, bound to the exact args_hash) / approve this and
// future (standing_grants upsert, default +90d) — is race-safe via
// expectedFrom state transitions (double decision ⇒ 409).
//
// The gateway releases the original call via POST .../confirmation/consume:
// approved_once is single-use (consumed_at; second consume ⇒
// denied_replayed) and expires 15 min after approval; approved_standing
// re-validates the live standing grant so revocation is immediately
// effective (invariant 2).
//
// Authz: the resource owner attribute (registry_resources.owner_user_id)
// or platform_admin decides. The internal endpoints are served only on
// the internal listener behind the gateway workload identity (S-359,
// workload_auth.go), and /confirmation/check additionally requires
// the agent to hold an active grant on the resource (S-359 PR-1) before
// any standing-grant match, pending row or owner inbox message.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	// confirmationOnceTTL: an approved_once decision releases the
	// bound call only within this window of its approval timestamp.
	confirmationOnceTTL = 15 * time.Minute
	// standingGrantDefaultExpiry: "approve this and future" defaults to
	// 90 days (spec §C).
	standingGrantDefaultExpiry = 90 * 24 * time.Hour
	// argsHashDisplayLen: how much of the args hash the owner-facing
	// inbox message shows.
	argsHashDisplayLen = 12
	// confirmationPendingFresh (ADR-0025 D4.2): a check for the same call
	// (resource, agent, tool, args_hash) while a pending row younger than
	// this exists returns that row's id, with no new row and no second
	// inbox message. An older pending row is expired and a new one asked
	// for, so an ignored request eventually reaches the owner again.
	confirmationPendingFresh = 24 * time.Hour
	// confirmationRenotifyAfter: a deduplicated check re-sends the owner's
	// inbox message only for a pending row with none that has not been
	// touched for this long, so it never races the first ask's own send
	// (or another re-send) and a lost message still goes out.
	confirmationRenotifyAfter = 2 * time.Minute
)

// Service-level sentinels mapped to HTTP codes by the handlers.
var (
	errConfirmationNotFound  = errors.New("confirmation not found")
	errConfirmationForbidden = errors.New("confirmation: caller lacks authority")
	errConfirmationConflict  = errors.New("confirmation: invalid state transition")
	errConfirmationNoOwner   = errors.New("confirmation: resource has no owner to decide")
	// errConfirmationNotGranted (S-359 PR-1): the agent holds no active
	// grant on the resource, so there is nothing to confirm.
	errConfirmationNotGranted = errors.New("confirmation: agent holds no active grant on resource")
)

// confirmationTime is the injectable clock (TTL/expiry evaluation).
// Production uses wall time; tests drive it to age approvals.
func (s *Server) confirmationTime() time.Time {
	if s.confirmationNow != nil {
		return s.confirmationNow()
	}
	return time.Now().UTC()
}

// ConfirmationCheckResult is the §C check response: `auto` when a live
// standing grant short-circuits the ask, `pending` with the confirmation
// id the owner decides on.
type ConfirmationCheckResult struct {
	Mode                   string `json:"mode"` // "auto" | "pending"
	ConfirmationID         string `json:"confirmation_id,omitempty"`
	MatchedStandingGrantID string `json:"matched_standing_grant_id,omitempty"`
}

// ConfirmationConsumeResult is the §C consume response the gateway acts
// on. Reason is agent-visible on denials (e.g. denied_by_owner: <why>).
type ConfirmationConsumeResult struct {
	Allowed                bool   `json:"allowed"`
	Mode                   string `json:"mode,omitempty"` // "once" | "standing"
	Reason                 string `json:"reason,omitempty"`
	MatchedStandingGrantID string `json:"matched_standing_grant_id,omitempty"`
}

// ── Service ──────────────────────────────────────────────────────────────

// requestConfirmation runs the §C check: standing-first, then create
// pending row + owner inbox message.
//
// ADR-0025 D4.2: a check for a call that already has a fresh pending row
// (same resource, agent, tool, args_hash and owner) returns that row's id
// without a new row or inbox message, and audits confirmation.deduplicated.
// display is the caller's owner-facing summary, already normalised.
//
// S-359 PR-1: the agent must hold an active grant on the resource (the
// /policy snapshot source) BEFORE anything else — an ungranted pair
// gets errConfirmationNotGranted with no standing-grant match, no
// pending row and no owner inbox message (only a denial audit row).
func (s *Server) requestConfirmation(ctx context.Context, resourceID, agentID, tool, argsHash, display string) (*ConfirmationCheckResult, error) {
	if resourceID == storage.SystemExecResourceID {
		// ADR-0028: exec asks come from the agent's own route. No agent
		// holds a grant on system-exec, so the gate below refuses too.
		s.auditConfirmationNotGranted(ctx, resourceID, agentID, tool)
		return nil, errConfirmationNotGranted
	}
	if _, _, err := s.activeGrantFor(ctx, agentID, resourceID); err != nil {
		if errors.Is(err, errGrantNotHeld) {
			s.auditConfirmationNotGranted(ctx, resourceID, agentID, tool)
			return nil, errConfirmationNotGranted
		}
		return nil, err
	}
	resource, err := s.store.GetResourceByID(ctx, resourceID)
	if err != nil {
		return nil, confirmationLookupError(err)
	}
	agent, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return nil, confirmationLookupError(err)
	}
	now := s.confirmationTime()

	// Standing grants are checked FIRST (spec §C). A live match
	// (not revoked, not expired) auto-approves and is audited with the
	// matched grant id.
	if grant, err := s.store.FindLiveStandingGrant(ctx, resourceID, agentID, tool, now); err == nil {
		s.auditConfirmation(ctx, "user", resource.OwnerUserID, "confirmation.standing_match", resourceID, map[string]any{
			"agent_id":               agentID,
			"tool":                   tool,
			"matched_standing_grant": grant.ID,
		})
		return &ConfirmationCheckResult{Mode: "auto", MatchedStandingGrantID: grant.ID}, nil
	} else if !errors.Is(err, storage.ErrNotFound) {
		return nil, err
	}

	if strings.TrimSpace(resource.OwnerUserID) == "" {
		// Nobody holds the owner attribute ⇒ nobody can decide. The
		// gated call cannot proceed (deviation noted in WORKLOG: spec
		// assumes an owner exists for gated operations).
		return nil, errConfirmationNoOwner
	}

	row, outcome, err := s.store.CreateOrReusePendingConfirmation(ctx, &domain.PendingConfirmation{
		ResourceID:  resource.ID,
		AgentID:     agentID,
		Tool:        tool,
		ArgsHash:    argsHash,
		State:       domain.ConfirmationPending,
		RequestedBy: resource.OwnerUserID,
		Display:     display,
	}, now.Add(-confirmationPendingFresh), now.Add(-confirmationRenotifyAfter))
	if err != nil {
		return nil, err
	}
	if outcome != storage.ConfirmationCreated {
		s.auditConfirmation(ctx, "system", uuid.Nil.String(), "confirmation.deduplicated", resourceID, map[string]any{
			"confirmation_id": row.ID, "agent_id": agentID, "tool": truncateAuditField(tool),
		})
	}
	// The owner's inbox message is best-effort. The store says who sends
	// it: the check that created the row, or the one check that claimed a
	// row whose message never went out (ConfirmationReclaimed), so
	// concurrent checks for one call send one message.
	if outcome == storage.ConfirmationCreated || outcome == storage.ConfirmationReclaimed {
		row = s.notifyConfirmationOwner(ctx, resource, row, agent)
	}
	return &ConfirmationCheckResult{Mode: "pending", ConfirmationID: row.ID}, nil
}

// confirmationLookupError maps a missing resource or agent to
// errConfirmationNotFound.
func confirmationLookupError(err error) error {
	if errors.Is(err, storage.ErrNotFound) {
		return errConfirmationNotFound
	}
	return err
}

// notifyConfirmationOwner sends the owner's inbox message and links it to
// the confirmation. Best-effort like every other inbox emit in this
// codebase: a failed notification must not fail the workflow row that
// already committed, so it returns the confirmation as it stands. The
// 3-action payload: agent name, tool, resource name, the caller's display
// (ADR-0025 D4.3, escaped for the markdown renderer), args_hash prefix,
// created.
func (s *Server) notifyConfirmationOwner(ctx context.Context, resource *domain.RegistryResource, created *domain.PendingConfirmation, agent *domain.Agent) *domain.PendingConfirmation {
	tool := trimRunes(oneLineText(created.Tool), confirmationToolShownMax)
	message := fmt.Sprintf("Confirmation required: %s on %s", tool, resource.Name)
	subject := fmt.Sprintf("Approve %s on %s?", tool, resource.Name)
	if created.ResourceID == storage.SystemExecResourceID {
		program := strings.TrimPrefix(tool, domain.ExecConfirmToolPrefix)
		message = fmt.Sprintf("Command approval required: %s", program)
		subject = fmt.Sprintf("Allow %s to run %s?", oneLineText(confirmationAgentLabel(agent, created.AgentID)), program)
	}
	// RequestedBy is the decider: the resource owner for TG-8, the
	// squad owner for exec.
	msg, err := s.store.CreateInboxMessage(ctx, &domain.InboxMessage{
		UserID:  created.RequestedBy,
		Kind:    domain.InboxActionRequired,
		Message: trimRunes(message, maxInboxSubjectChars),
		Subject: trimRunes(subject, maxInboxSubjectChars),
		Body: confirmationInboxBody(confirmationAgentLabel(agent, created.AgentID), created.Tool, resource.Name,
			created.Display, created.ArgsHash, created.CreatedAt),
	})
	if err != nil {
		return created
	}
	updated, err := s.store.UpdateConfirmationState(ctx, created.ID, domain.ConfirmationPending, storage.ConfirmationUpdate{
		State:          domain.ConfirmationPending,
		InboxMessageID: &msg.ID,
	})
	if err != nil {
		return created
	}
	return updated
}

// approveConfirmationOnce: owner (or admin) releases the single bound
// call. TTL starts here (approved_at); consume enforces it.
func (s *Server) approveConfirmationOnce(ctx context.Context, caller *domain.User, confID string) (*domain.PendingConfirmation, error) {
	conf, resource, err := s.loadConfirmationAndResource(ctx, confID)
	if err != nil {
		return nil, err
	}
	if err := s.confirmationAuthority(ctx, caller, resource, conf.AgentID); err != nil {
		return nil, err
	}
	if conf.State != domain.ConfirmationPending {
		return nil, errConfirmationConflict
	}
	now := s.confirmationTime()
	auditCtx := withConfirmationAudit(ctx, "user", caller.ID, "confirmation.approve_once", resource.ID, map[string]any{
		"confirmation_id": conf.ID, "agent_id": conf.AgentID, "tool": conf.Tool,
	})
	updated, err := s.store.UpdateConfirmationState(auditCtx, conf.ID, domain.ConfirmationPending, storage.ConfirmationUpdate{
		State:      domain.ConfirmationApprovedOnce,
		ApprovedAt: &now,
		DecidedBy:  caller.ID,
		DecidedAt:  &now,
	})
	if err != nil {
		return nil, mapConfirmationStoreErr(err)
	}
	s.notifyConfirmationAgent(ctx, caller, updated, resource, confirmationDecision{state: domain.ConfirmationApprovedOnce})
	return updated, nil
}

// approveConfirmationStanding: owner (or admin) upserts the standing
// grant (default +90d) AND satisfies the current call — consume of this
// confirmation with the same args_hash behaves like approved_once's
// first consume, backed by the standing grant.
//
// scope is for exec confirmations only (ADR-0028 D3): "exact" (default)
// or "family"; it picks the grant's tool (standingGrantTool).
func (s *Server) approveConfirmationStanding(ctx context.Context, caller *domain.User, confID string, expiry *time.Time, scope string) (*domain.PendingConfirmation, *domain.StandingGrant, error) {
	conf, resource, err := s.loadConfirmationAndResource(ctx, confID)
	if err != nil {
		return nil, nil, err
	}
	if err := s.confirmationAuthority(ctx, caller, resource, conf.AgentID); err != nil {
		return nil, nil, err
	}
	tool, err := standingGrantTool(conf, scope)
	if err != nil {
		return nil, nil, err
	}
	if conf.State != domain.ConfirmationPending {
		return nil, nil, errConfirmationConflict
	}
	now := s.confirmationTime()
	expiresAt := now.Add(standingGrantDefaultExpiry)
	if expiry != nil {
		expiresAt = *expiry
	}
	// S-456: the decision, the standing grant and the audit entry (the
	// store adds standing_grant_id) commit together, or none of them do.
	md := map[string]any{
		"confirmation_id": conf.ID, "agent_id": conf.AgentID, "tool": conf.Tool,
		"expires_at": expiresAt.Format(time.RFC3339),
	}
	if conf.ResourceID == storage.SystemExecResourceID {
		md["scope"] = execScopeOrDefault(scope)
		md["grant_tool"] = truncateAuditField(tool)
	}
	auditCtx := withConfirmationAudit(ctx, "user", caller.ID, "confirmation.approve_standing", resource.ID, md)
	updated, grant, err := s.store.ApproveConfirmationStanding(auditCtx, conf.ID, now, &domain.StandingGrant{
		ResourceID: resource.ID,
		AgentID:    conf.AgentID,
		Tool:       tool,
		ExpiresAt:  expiresAt,
		CreatedBy:  caller.ID,
	})
	if err != nil {
		return nil, nil, mapConfirmationStoreErr(err)
	}
	s.notifyConfirmationAgent(ctx, caller, updated, resource, confirmationDecision{state: domain.ConfirmationApprovedStanding, expiresAt: expiresAt})
	return updated, grant, nil
}

// denyConfirmation: owner (or admin) denies. The reason is stored,
// audited, and surfaced to the agent through the consume response
// (`denied_by_owner: <reason>`) plus a confirmation_denied inbox
// outcome message to the deciding owner's record (mirror of slice B's
// grant_denied pattern; the inbox is user-only in v1, so the agent's
// visible channel is the consume reply — deviation noted in WORKLOG).
// ADR-0025 R3: a git push denial is also sent to the agent as a message.
func (s *Server) denyConfirmation(ctx context.Context, caller *domain.User, confID, reason string) (*domain.PendingConfirmation, error) {
	conf, resource, err := s.loadConfirmationAndResource(ctx, confID)
	if err != nil {
		return nil, err
	}
	if err := s.confirmationAuthority(ctx, caller, resource, conf.AgentID); err != nil {
		return nil, err
	}
	if conf.State != domain.ConfirmationPending {
		return nil, errConfirmationConflict
	}
	if strings.TrimSpace(reason) == "" {
		reason = "denied"
	}
	auditCtx := withConfirmationAudit(ctx, "user", caller.ID, "confirmation.deny", resource.ID, map[string]any{
		"confirmation_id": conf.ID, "agent_id": conf.AgentID, "tool": conf.Tool, "reason": reason,
	})
	decidedAt := s.confirmationTime()
	updated, err := s.store.UpdateConfirmationState(auditCtx, conf.ID, domain.ConfirmationPending, storage.ConfirmationUpdate{
		State:        domain.ConfirmationDenied,
		DeniedReason: reason,
		DecidedBy:    caller.ID,
		DecidedAt:    &decidedAt,
	})
	if err != nil {
		return nil, mapConfirmationStoreErr(err)
	}
	// Best-effort outcome message (slice B pattern: never fail the
	// committed transition on notification trouble).
	_, _ = s.store.CreateInboxMessage(ctx, &domain.InboxMessage{
		UserID:  conf.RequestedBy,
		Kind:    domain.InboxKind("confirmation_denied"),
		Message: "Confirmation denied",
		Subject: trimRunes(fmt.Sprintf("Denied: %s on %s", oneLineText(conf.Tool), resource.Name), maxInboxSubjectChars),
		Body: fmt.Sprintf("You denied confirmation %s for agent %s running %s (args %s): %s",
			conf.ID, markdownName(s.confirmationAgentName(ctx, conf.AgentID)), markdownInlineCode(trimRunes(conf.Tool, confirmationToolShownMax)),
			markdownInlineCode(shortArgsHash(conf.ArgsHash)), reason),
	})
	s.notifyConfirmationAgent(ctx, caller, updated, resource, confirmationDecision{state: domain.ConfirmationDenied, reason: reason})
	return updated, nil
}

// consumeConfirmation releases (or refuses) the gated call. Called by
// the gateway after the owner's decision. The args_hash must match the
// hash the confirmation was bound to — approvals never leak across
// argument sets.
//
// S-359 (defense in depth): an approved confirmation is released
// only while the agent still holds an active grant on the resource
// (same source as the /policy snapshot). A grant revoked between check
// and consume yields {allowed:false, reason:"grant_revoked"} and the
// approval is NOT claimed (an approved_once row stays unconsumed).
func (s *Server) consumeConfirmation(ctx context.Context, confID, argsHash string) (*ConfirmationConsumeResult, error) {
	conf, err := s.store.GetPendingConfirmation(ctx, confID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, errConfirmationNotFound
		}
		return nil, err
	}
	if conf.ResourceID == storage.SystemExecResourceID {
		// ADR-0028: exec confirmations are consumed by the agent's own
		// route (consumeExecConfirmation), never through the gateway.
		return nil, errConfirmationNotFound
	}
	if conf.ArgsHash != argsHash {
		return &ConfirmationConsumeResult{Allowed: false, Reason: "args_hash_mismatch"}, nil
	}
	now := s.confirmationTime()
	if conf.State == domain.ConfirmationApprovedOnce || conf.State == domain.ConfirmationApprovedStanding {
		if _, _, gErr := s.activeGrantFor(ctx, conf.AgentID, conf.ResourceID); gErr != nil {
			if !errors.Is(gErr, errGrantNotHeld) {
				return nil, gErr
			}
			s.auditConfirmationDenied(ctx, conf.ResourceID, conf.AgentID, conf.Tool, "grant_revoked",
				map[string]any{"confirmation_id": conf.ID})
			return &ConfirmationConsumeResult{Allowed: false, Reason: "grant_revoked"}, nil
		}
	}
	switch conf.State {
	case domain.ConfirmationApprovedOnce:
		return s.consumeApprovedOnce(ctx, conf, now)
	case domain.ConfirmationApprovedStanding:
		return s.consumeStanding(ctx, conf, now)
	}
	return confirmationUnapprovedOutcome(conf), nil
}

// consumeApprovedOnce handles the single-use claim for an approved_once
// confirmation. Single-use claim is race-safe: expectedFrom=approved_once.
// A concurrent consume that won the race leaves us conflicting ⇒ the call
// is a replay.
func (s *Server) consumeApprovedOnce(ctx context.Context, conf *domain.PendingConfirmation, now time.Time) (*ConfirmationConsumeResult, error) {
	if conf.ConsumedAt != nil {
		return &ConfirmationConsumeResult{Allowed: false, Reason: "denied_replayed"}, nil
	}
	if conf.ApprovedAt == nil || now.Sub(*conf.ApprovedAt) > confirmationOnceTTL {
		// TTL elapsed: mark expired (best-effort; the answer
		// stands even if the write races away).
		_, _ = s.store.UpdateConfirmationState(ctx, conf.ID, domain.ConfirmationApprovedOnce,
			storage.ConfirmationUpdate{State: domain.ConfirmationExpired})
		return &ConfirmationConsumeResult{Allowed: false, Reason: "approval_expired"}, nil
	}
	consumed := now
	if _, uErr := s.store.UpdateConfirmationState(ctx, conf.ID, domain.ConfirmationApprovedOnce,
		storage.ConfirmationUpdate{State: domain.ConfirmationApprovedOnce, ConsumedAt: &consumed}); uErr != nil {
		if errors.Is(uErr, storage.ErrConflict) {
			return &ConfirmationConsumeResult{Allowed: false, Reason: "denied_replayed"}, nil
		}
		return nil, uErr
	}
	return &ConfirmationConsumeResult{Allowed: true, Mode: "once"}, nil
}

// consumeStanding re-validates a standing approval at consume time so a
// revoke between approval and consume is immediately effective
// (invariant 2).
func (s *Server) consumeStanding(ctx context.Context, conf *domain.PendingConfirmation, now time.Time) (*ConfirmationConsumeResult, error) {
	grant, gErr := s.store.FindLiveStandingGrant(ctx, conf.ResourceID, conf.AgentID, conf.Tool, now)
	if gErr != nil {
		if errors.Is(gErr, storage.ErrNotFound) {
			return &ConfirmationConsumeResult{Allowed: false, Reason: "standing_grant_not_live"}, nil
		}
		return nil, gErr
	}
	s.auditConfirmation(ctx, "system", uuid.Nil.String(), "confirmation.standing_match", conf.ResourceID, map[string]any{
		"confirmation_id": conf.ID, "agent_id": conf.AgentID, "tool": conf.Tool,
		"matched_standing_grant": grant.ID,
	})
	return &ConfirmationConsumeResult{Allowed: true, Mode: "standing", MatchedStandingGrantID: grant.ID}, nil
}

func (s *Server) loadConfirmationAndResource(ctx context.Context, confID string) (*domain.PendingConfirmation, *domain.RegistryResource, error) {
	conf, err := s.store.GetPendingConfirmation(ctx, confID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, nil, errConfirmationNotFound
		}
		return nil, nil, err
	}
	resource, err := s.store.GetResourceByID(ctx, conf.ResourceID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, nil, errConfirmationNotFound
		}
		return nil, nil, err
	}
	return conf, resource, nil
}

// requireConfirmationAuthority: the resource owner attribute or
// platform_admin decides confirmations (same authority model as
// slice B's grant workflow).
func requireConfirmationAuthority(caller *domain.User, resource *domain.RegistryResource) error {
	if caller == nil {
		return errConfirmationForbidden
	}
	if caller.ID == resource.OwnerUserID || caller.Role == domain.RolePlatformAdmin {
		return nil
	}
	return errConfirmationForbidden
}

func mapConfirmationStoreErr(err error) error {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return errConfirmationNotFound
	case errors.Is(err, storage.ErrConflict):
		return errConfirmationConflict
	default:
		return err
	}
}

func shortArgsHash(h string) string {
	if len(h) <= argsHashDisplayLen {
		return h
	}
	return h[:argsHashDisplayLen] + "…"
}

// auditConfirmation writes a best-effort audit entry with a JSON
// metadata payload (mirrors the record*Audit helpers, ctx-based for
// service callers that have no *http.Request).
//
// It writes after the fact, so it is for denials and observations only
// (S-456). A decision that changes stored state attaches
// confirmationAuditEntry to the context with withConfirmationAudit, so the
// entry commits with the change.
func (s *Server) auditConfirmation(ctx context.Context, actorType, actorID, action, resourceID string, metadata map[string]any) {
	entry := confirmationAuditEntry(actorType, actorID, action, resourceID, metadata)
	if err := s.store.RecordAudit(ctx, entry); err != nil {
		noteAuditWriteFailure(action, entry.ResourceType, resourceID, err)
	}
}

// confirmationAuditEntry builds a tool_resource audit entry.
func confirmationAuditEntry(actorType, actorID, action, resourceID string, metadata map[string]any) *domain.AuditEntry {
	payload, err := json.Marshal(metadata)
	if err != nil {
		payload = json.RawMessage(`{}`)
	}
	return &domain.AuditEntry{
		ActorType:    actorType,
		ActorID:      actorID,
		Action:       action,
		ResourceType: "tool_resource",
		ResourceID:   resourceID,
		Metadata:     payload,
	}
}

// withConfirmationAudit attaches a confirmation audit entry to ctx so the
// next store change writes it in the same transaction (S-456).
func withConfirmationAudit(ctx context.Context, actorType, actorID, action, resourceID string, metadata map[string]any) context.Context {
	return storage.WithPendingAudit(ctx, confirmationAuditEntry(actorType, actorID, action, resourceID, metadata))
}

// auditConfirmationNotGranted records a refused confirmation check
// (S-359 PR-1). audit_log ids are uuid columns: the actor is the nil
// system UUID and a non-canonical resource id goes to metadata only.
func (s *Server) auditConfirmationNotGranted(ctx context.Context, resourceID, agentID, tool string) {
	s.auditConfirmationDenied(ctx, resourceID, agentID, tool, "not_granted", nil)
}

// auditConfirmationDenied writes a confirmation.denied row with the
// internal caller's admission details; extra is merged into metadata.
func (s *Server) auditConfirmationDenied(ctx context.Context, resourceID, agentID, tool, reason string, extra map[string]any) {
	md := map[string]any{
		"agent_id": truncateAuditField(agentID),
		"tool":     truncateAuditField(tool),
		"reason":   reason,
	}
	for k, v := range extra {
		md[k] = v
	}
	if caller, ok := ctx.Value(internalCallerKey{}).(internalCaller); ok {
		md["actor"] = caller.actor
		md["remote_addr"] = caller.remoteAddr
	}
	if _, err := uuid.Parse(resourceID); err != nil || len(resourceID) != 36 {
		md["resource"] = truncateAuditField(resourceID)
		resourceID = ""
	}
	s.auditConfirmation(ctx, "system", uuid.Nil.String(), "confirmation.denied", resourceID, md)
}

// ── HTTP handlers ────────────────────────────────────────────────────────

func writeConfirmationError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errConfirmationNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, errConfirmationForbidden):
		writeError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, errConfirmationConflict):
		writeError(w, http.StatusConflict, "invalid_transition", err.Error())
	case errors.Is(err, errConfirmationNoOwner):
		writeError(w, http.StatusBadRequest, "no_owner", err.Error())
	case errors.Is(err, errInvalidStandingScope):
		writeError(w, http.StatusBadRequest, "invalid_scope", err.Error())
	case errors.Is(err, errConfirmationNotGranted):
		writeError(w, http.StatusForbidden, "resource_not_granted", "agent holds no active grant on this resource")
	default:
		writeError(w, http.StatusInternalServerError, "internal", "confirmation request failed")
	}
}

// confirmationCheckHandler handles POST /internal/v1/confirmation/check
// (gateway trust class: internal listener, gateway workload identity,
// same as /policy and /credentials).
// agent_id must be a UUID (400 invalid_agent_id) holding an active
// grant on resource_id (403 resource_not_granted, no side effects).
// Request:  {resource_id, agent_id, tool, args_hash, display?}
// Response: {mode: "auto"|"pending", confirmation_id?, matched_standing_grant_id?}
// display (ADR-0025 D4.3, optional) is the owner-facing summary; control
// and format characters other than newline become a visible <U+XXXX>
// marker and it is capped at 2 KiB.
// A caller that sends none (gateways before ADR-0025) is unchanged.
func (s *Server) confirmationCheckHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ResourceID string `json:"resource_id"`
		AgentID    string `json:"agent_id"`
		Tool       string `json:"tool"`
		ArgsHash   string `json:"args_hash"`
		Display    string `json:"display"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.ResourceID) == "" || strings.TrimSpace(req.AgentID) == "" ||
		strings.TrimSpace(req.Tool) == "" || strings.TrimSpace(req.ArgsHash) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "resource_id, agent_id, tool and args_hash are required")
		return
	}
	if !validAgentID(strings.TrimSpace(req.AgentID)) {
		writeError(w, http.StatusBadRequest, "invalid_agent_id", "agent_id must be a well-formed UUID")
		return
	}
	result, err := s.requestConfirmation(r.Context(), req.ResourceID, req.AgentID, req.Tool, req.ArgsHash,
		normalizeConfirmationDisplay(req.Display))
	if err != nil {
		writeConfirmationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// confirmationConsumeHandler handles POST /internal/v1/confirmation/consume.
// Request:  {id, args_hash}
// Response: {allowed, mode?, reason?, matched_standing_grant_id?}
func (s *Server) confirmationConsumeHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID       string `json:"id"`
		ArgsHash string `json:"args_hash"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.ArgsHash) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "id and args_hash are required")
		return
	}
	result, err := s.consumeConfirmation(r.Context(), req.ID, req.ArgsHash)
	if err != nil {
		writeConfirmationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// listConfirmationsHandler handles GET /api/v1/confirmations?mine=true&state=&inbox_message_id=.
// mine=true → confirmations the caller owns the decision for
// (requested_by = caller). Admins see everything without mine.
// inbox_message_id narrows to the confirmation one inbox message asks
// about, in any state (ADR-0028 D5: the Inbox card shows a chat answer).
func (s *Server) listConfirmationsHandler(w http.ResponseWriter, r *http.Request) {
	caller := currentUser(r.Context())
	filter := storage.ConfirmationFilter{
		State:          r.URL.Query().Get("state"),
		InboxMessageID: r.URL.Query().Get("inbox_message_id"),
	}
	if filter.InboxMessageID != "" && !isUUID(filter.InboxMessageID) {
		writeError(w, http.StatusBadRequest, "invalid_request", "inbox_message_id must be a UUID")
		return
	}
	if r.URL.Query().Get("mine") == "true" {
		filter.RequestedBy = caller.ID
	} else if caller.Role != domain.RolePlatformAdmin {
		filter.RequestedBy = caller.ID
	}
	confs, err := s.store.ListPendingConfirmations(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to list confirmations")
		return
	}
	// ADR-0025 D4.3: the card names the agent, not only its id.
	names := map[string]string{}
	for _, c := range confs {
		name, ok := names[c.AgentID]
		if !ok {
			name = s.confirmationAgentName(r.Context(), c.AgentID)
			if name == c.AgentID {
				name = ""
			}
			names[c.AgentID] = name
		}
		c.AgentName = name
	}
	// ADR-0028 D5: who answered, by name.
	refs := make([]actorRef, 0, len(confs))
	for _, c := range confs {
		refs = append(refs, actorRef{kind: "user", id: c.DecidedBy})
	}
	deciders := s.resolveActorDisplays(r.Context(), refs)
	for _, c := range confs {
		c.DecidedByName = deciders["user:"+c.DecidedBy]
	}
	writeJSON(w, http.StatusOK, confs)
}

// confirmationAgentName is the agent's name, or its id when the agent
// cannot be read (deleted agents keep their confirmation rows).
func (s *Server) confirmationAgentName(ctx context.Context, agentID string) string {
	agent, err := s.store.GetAgent(ctx, agentID)
	if err != nil {
		return agentID
	}
	return confirmationAgentLabel(agent, agentID)
}

// approveConfirmationOnceHandler handles POST /api/v1/confirmations/{confID}/approve-once.
func (s *Server) approveConfirmationOnceHandler(w http.ResponseWriter, r *http.Request) {
	updated, err := s.approveConfirmationOnce(r.Context(), currentUser(r.Context()), chi.URLParam(r, "confID"))
	if err != nil {
		writeConfirmationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// approveConfirmationStandingHandler handles POST /api/v1/confirmations/{confID}/approve-standing
// with optional body {expiry: RFC3339, scope: "exact"|"family"}; scope is
// for exec confirmations only.
func (s *Server) approveConfirmationStandingHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Expiry *time.Time `json:"expiry"`
		Scope  string     `json:"scope"`
	}
	// Body is optional; a malformed one is a 400 only when present.
	if r.ContentLength > 0 && !decodeJSON(w, r, &req) {
		return
	}
	updated, grant, err := s.approveConfirmationStanding(r.Context(), currentUser(r.Context()), chi.URLParam(r, "confID"), req.Expiry, req.Scope)
	if err != nil {
		writeConfirmationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"confirmation":   updated,
		"standing_grant": grant,
	})
}

// denyConfirmationHandler handles POST /api/v1/confirmations/{confID}/deny {reason}.
func (s *Server) denyConfirmationHandler(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Reason string `json:"reason"`
	}
	if r.ContentLength > 0 && !decodeJSON(w, r, &req) {
		return
	}
	updated, err := s.denyConfirmation(r.Context(), currentUser(r.Context()), chi.URLParam(r, "confID"), req.Reason)
	if err != nil {
		writeConfirmationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// listStandingGrantsHandler handles GET /api/v1/standing-grants.
// Owner sees grants on their own resources; platform_admin sees all.
func (s *Server) listStandingGrantsHandler(w http.ResponseWriter, r *http.Request) {
	caller := currentUser(r.Context())
	filter := storage.StandingGrantFilter{}
	if caller.Role != domain.RolePlatformAdmin {
		filter.OwnerUserID = caller.ID
	}
	grants, err := s.store.ListStandingGrants(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to list standing grants")
		return
	}
	writeJSON(w, http.StatusOK, grants)
}

// revokeStandingGrantHandler handles DELETE /api/v1/standing-grants/{grantID}.
// Owner of the grant's resource (or platform_admin) revokes; the soft
// delete is one row update, effective immediately (invariant 2 — the
// gateway's own cache TTL ≤30s bounds the cluster-wide view).
func (s *Server) revokeStandingGrantHandler(w http.ResponseWriter, r *http.Request) {
	caller := currentUser(r.Context())
	grantID := chi.URLParam(r, "grantID")
	grant, err := s.store.GetStandingGrant(r.Context(), grantID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "standing grant not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "failed to load standing grant")
		return
	}
	resource, err := s.store.GetResourceByID(r.Context(), grant.ResourceID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "standing grant resource not found")
		return
	}
	if err := s.confirmationAuthority(r.Context(), caller, resource, grant.AgentID); err != nil {
		if !errors.Is(err, errConfirmationForbidden) {
			writeError(w, http.StatusInternalServerError, "internal", "failed to check standing grant authority")
			return
		}
		writeError(w, http.StatusForbidden, "forbidden", "standing grant: caller lacks authority")
		return
	}
	auditCtx := withConfirmationAudit(r.Context(), "user", caller.ID, "standing_grant.revoke", grant.ResourceID, map[string]any{
		"standing_grant_id": grantID, "agent_id": grant.AgentID, "tool": grant.Tool,
	})
	revoked, err := s.store.RevokeStandingGrant(auditCtx, grantID, s.confirmationTime())
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "standing grant not found or already revoked")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal", "failed to revoke standing grant")
		return
	}
	writeJSON(w, http.StatusOK, revoked)
}
