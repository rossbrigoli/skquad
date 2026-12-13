// TG-8 slice C2: gateway confirmation-gate enforcement
// (docs/tg8-grant-approvals-spec.md §C).
//
// Every typed dispatch (web/rest/mcp/git) runs confirmationGate BEFORE
// driver invocation. Ungated grants pass straight through (zero CP
// calls). Gated dispatches:
//
//   - No X-Skquad-Confirmation-Id header → POST /confirmation/check.
//     mode=auto (live standing grant) proceeds with the matched id
//     audited; mode=pending does NOT execute — the agent gets 202
//     pending_confirmation with the id to retry with after approval.
//   - Header present → POST /confirmation/consume {id, args_hash}.
//     allowed proceeds (mode once/standing audited); denied returns 403
//     with the CP reason verbatim under a stable code.
//   - CP unreachable/error → FAIL CLOSED: 503 confirmation_unavailable.
//     A gated call never executes without a positive CP answer.
//
// Every gated dispatch emits one audit event carrying the gate outcome
// (auto|once|standing|pending|denied|unavailable + ids) on the
// existing audit.Event path.
package httpapi

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/confirmation"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

// ConfirmationIDHeader carries the confirmation id an agent retries
// with after the owner approves (one-shot or standing).
const ConfirmationIDHeader = "X-Skquad-Confirmation-Id"

// ConfirmationClient is the CP confirmation surface the gate needs.
type ConfirmationClient interface {
	Check(ctx context.Context, resourceID, agentID, tool, argsHash string) (*confirmation.CheckResult, error)
	Consume(ctx context.Context, id, argsHash string) (*confirmation.ConsumeResult, error)
}

// pendingConfirmationHint is the agent-facing retry instruction on 202.
const pendingConfirmationHint = "owner approval required; retry with header " + ConfirmationIDHeader + " after approval"

// confirmationGate evaluates the TG-8 §C gate for one dispatch.
// Returns (ctx, true) when the driver may run — ctx carries the
// confirmation-satisfied marker. Returns (nil, false) when the gate
// already wrote the terminal response; the caller must return.
//
// tool is the confirmation identity (MCP tool name, or the operation
// for web/rest/git); payload is the canonical body hashed for binding
// (git: the trailing path — the packfile stream is never buffered).
func (s *Server) confirmationGate(
	w http.ResponseWriter, r *http.Request,
	c *callAudit,
	grant *policy.Grant,
	tool string,
	payload []byte,
) (context.Context, bool) {
	required, configProblem := policy.ConfirmationRequirement(grant, tool)
	if !required {
		return r.Context(), true
	}
	if configProblem != "" {
		// S-365: malformed gating config fails closed: the call is gated
		// as if confirmation were required. Surface why.
		log.Printf("confirmation gate: malformed gating config on resource %s (%s); requiring owner confirmation", grant.ResourceID, configProblem)
	}
	g := &gatedCall{
		s: s, w: w, r: r,
		reqID: c.reqID, agentID: c.agentID, operation: c.operation,
		resourceID:    grant.ResourceID,
		tool:          tool,
		configProblem: configProblem,
		argsHash:      confirmation.ArgsHash(grant.ResourceID, c.operation, payload),
	}

	if s.deps.Confirmation == nil {
		// Gated grant but no confirmation client wired: fail closed.
		return g.failClosed("", "confirmation client not configured")
	}
	if confID := strings.TrimSpace(r.Header.Get(ConfirmationIDHeader)); confID != "" {
		return g.consume(confID)
	}
	return g.check()
}

// msgConfirmationUnavailable answers every fail-closed gate outcome.
const msgConfirmationUnavailable = "confirmation service unreachable; failing closed"

// gatedCall is one dispatch going through the confirmation gate.
type gatedCall struct {
	s                                     *Server
	w                                     http.ResponseWriter
	r                                     *http.Request
	reqID, agentID, operation, resourceID string
	tool, configProblem, argsHash         string
}

// audit emits the gate's audit event for outcome (auto, once, standing,
// pending, denied or unavailable) with the ids and reason that apply.
func (g *gatedCall) audit(outcome string, code int, confirmationID, standingID, reason string) {
	detail := map[string]any{"gate": outcome}
	for k, v := range map[string]string{
		"config_problem":    g.configProblem,
		"confirmation_id":   confirmationID,
		"standing_grant_id": standingID,
		"reason":            reason,
	} {
		if v != "" {
			detail[k] = v
		}
	}
	b, err := json.Marshal(detail)
	if err != nil {
		b = []byte(`{"gate":"` + outcome + `"}`)
	}
	decision := audit.DecisionAllow
	if outcome == "pending" || outcome == "denied" || outcome == "unavailable" {
		decision = audit.DecisionDeny
	}
	g.s.deps.Audit.Emit(audit.Event{
		Timestamp:  time.Now(),
		RequestID:  g.reqID,
		AgentID:    g.agentID,
		Resource:   g.resourceID,
		Operation:  g.operation,
		Decision:   decision,
		StatusCode: code,
		Detail:     string(b),
	})
}

// failClosed refuses the call with 503: a gated call never executes
// without a positive CP answer.
func (g *gatedCall) failClosed(confirmationID, reason string) (context.Context, bool) {
	g.audit("unavailable", http.StatusServiceUnavailable, confirmationID, "", reason)
	writeError(g.w, http.StatusServiceUnavailable, "confirmation_unavailable", msgConfirmationUnavailable)
	return nil, false
}

// consume redeems the confirmation id the agent retried with.
func (g *gatedCall) consume(confID string) (context.Context, bool) {
	res, err := g.s.deps.Confirmation.Consume(g.r.Context(), confID, g.argsHash)
	if err != nil {
		return g.failClosed(confID, "consume: "+err.Error())
	}
	if !res.Allowed {
		reason := orDefault(res.Reason, "denied_by_owner")
		g.audit("denied", http.StatusForbidden, confID, res.MatchedStandingGrantID, reason)
		writeJSON(g.w, http.StatusForbidden, map[string]string{
			"error":   "confirmation_denied",
			"reason":  confirmationDenialCode(reason),
			"message": reason,
		})
		return nil, false
	}
	g.audit(orDefault(res.Mode, "once"), http.StatusOK, confID, res.MatchedStandingGrantID, "")
	return drivers.WithConfirmationSatisfied(g.r.Context()), true
}

// check asks the CP whether a standing grant covers the call; otherwise
// the call waits for the owner (202 pending_confirmation).
func (g *gatedCall) check() (context.Context, bool) {
	res, err := g.s.deps.Confirmation.Check(g.r.Context(), g.resourceID, g.agentID, g.tool, g.argsHash)
	if err != nil {
		return g.failClosed("", "check: "+err.Error())
	}
	switch res.Mode {
	case "auto":
		g.audit("auto", http.StatusOK, "", res.MatchedStandingGrantID, "")
		return drivers.WithConfirmationSatisfied(g.r.Context()), true
	case "pending":
		g.audit("pending", http.StatusAccepted, res.ConfirmationID, "", "")
		writeJSON(g.w, http.StatusAccepted, map[string]string{
			"error":           "pending_confirmation",
			"confirmation_id": res.ConfirmationID,
			"hint":            pendingConfirmationHint,
		})
		return nil, false
	default:
		// Unreachable via the client's validation, but fail closed anyway.
		return g.failClosed("", "unknown mode "+res.Mode)
	}
}

// confirmationDenialCode extracts the stable code from a CP denial
// reason ("denied_by_owner: not today" ⇒ "denied_by_owner"). Unknown
// prefixes pass through verbatim — the code space is CP-owned.
func confirmationDenialCode(reason string) string {
	known := map[string]bool{
		"denied_replayed":         true,
		"args_hash_mismatch":      true,
		"approval_expired":        true,
		"standing_grant_not_live": true,
		"denied_by_owner":         true,
		"confirmation_expired":    true,
		"confirmation_pending":    true,
	}
	code := reason
	if i := strings.Index(reason, ":"); i >= 0 {
		code = strings.TrimSpace(reason[:i])
	}
	if known[code] {
		return code
	}
	return strings.TrimSpace(reason)
}
