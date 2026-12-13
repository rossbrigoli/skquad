package httpapi

// MIG-6 (S-312): agent-facing HTTP route for the TG-10 ssh driver.
//
// The ssh driver (internal/drivers/ssh) shipped with TG-10 M1 but had no
// route: agents could discover ssh_exec via fetch-at-wake yet had no
// governed path to dispatch it. This closes the loop:
//
//	POST /v1/ssh/{resourceID}   body = the tool arguments JSON:
//	  {"tool":"ssh_exec","host":"...","command":"...","timeout_seconds":30}
//
// Pipeline mirrors the rest/mcp handlers: kill switch → authn → body
// cap → grant lookup (typed ssh resource, id-addressed) → driver
// dispatch → audit. The ssh tool name is carried in the body's "tool"
// field and must be one of the fixed ssh tool-family names; anything
// else is rejected 400 before the driver sees it.
//
// Confirmation semantics differ from rest/mcp/git HERE, deliberately:
// the ssh gate is CONDITIONAL (only deny-pattern hits are gated) and is
// owned by the driver itself (pattern-scoped tool identity,
// docs/tool-gateway.md §6.6). Running the generic confirmationGate on
// top would double-hash the payload under a different identity and
// break the driver's Consume binding. So this route does NOT call
// confirmationGate; it forwards X-Skquad-Confirmation-Id to the
// driver via Request.ConfirmationID, which is the approved-once /
// standing retry path the driver's gate consumes.
//
// A driver denial of the form "confirmation_required:<id>" maps to
// 202 pending_confirmation carrying the id the agent retries with —
// the same contract the generic gate publishes.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
)

// sshToolFamily is the closed set of operations routable to the ssh
// driver. Mirrors the driver's Handle switch; unknown names never reach
// the driver.
var sshToolFamily = map[string]bool{
	"ssh_exec":           true,
	"ssh_session_open":   true,
	"ssh_session_send":   true,
	"ssh_session_events": true,
	"ssh_session_close":  true,
	"ssh_apply":          true,
	"ssh_apply_status":   true,
}

// handleSSHCall runs the governed pipeline for one ssh tool dispatch.
func (s *Server) handleSSHCall(w http.ResponseWriter, r *http.Request) {
	resourceID := strings.TrimSpace(r.PathValue("resourceID"))
	// The operation is the tool name once known; pre-tool rejections
	// audit it as ssh_call.
	c := s.newCallAudit("ssh:"+resourceID, "ssh_call")

	if !validResourceID(resourceID) {
		writeBadResourceID(w, c.emit)
		return
	}
	if !s.gatewayOpen(w, r, c.emit) {
		return
	}
	principal := s.authenticateHeaders(w, r, c)
	if principal == nil {
		return
	}
	body, ok := s.readCappedBody(w, r, c.emit)
	if !ok {
		return
	}

	// 3. Tool extraction BEFORE dispatch: denied calls must still audit
	// what was attempted. Strict membership check — the closed family.
	var in struct {
		Tool string `json:"tool"`
	}
	if err := json.Unmarshal(body, &in); err != nil || !sshToolFamily[in.Tool] {
		c.emit(audit.DecisionDeny, http.StatusBadRequest, "unknown_ssh_tool")
		writeError(w, http.StatusBadRequest, "bad_request", "body must be JSON with a known ssh tool name")
		return
	}
	c.operation = in.Tool

	// 4. Grant lookup: the agent must hold a live grant to THIS ssh
	// resource (id-addressed, same contract as rest/mcp).
	grant := findGrant(principal, "ssh", resourceID)
	if grant == nil {
		c.emit(audit.DecisionDeny, http.StatusForbidden, "no_ssh_grant")
		writeError(w, http.StatusForbidden, "no_grant", "agent has no grant to this ssh resource")
		return
	}

	// 5. Driver dispatch. The ssh driver owns the conditional
	// deny-pattern confirmation gate (§6.6); the confirmation retry
	// header is forwarded, not evaluated here.
	drv, ok := s.driverOrNotFound(w, c.emit, "ssh")
	if !ok {
		return
	}
	resp, err := drv.Handle(r.Context(), governedRequest(r, principal, grant, c.operation, body))
	if err != nil {
		if writePendingConfirmation(w, err, c.emit) || writeDenial(w, err, c.emit, nil) {
			return
		}
		writeDriverFailure(w, err, c.emit, driverFailure{
			failCode: "ssh_failed",
			failMsg:  "ssh call failed (blocked by policy or unreachable target)",
		})
		return
	}
	s.writeDriverResponse(w, resp, c, grant)
}

// writePendingConfirmation answers a "confirmation_required:<id>" denial
// from the ssh driver with 202 and the id to retry with, and reports
// whether err was one.
func writePendingConfirmation(w http.ResponseWriter, err error, emit emitFunc) bool {
	var denied *drivers.DeniedError
	if !errors.As(err, &denied) {
		return false
	}
	confID, isPending := strings.CutPrefix(denied.Reason, "confirmation_required:")
	if !isPending || confID == "" {
		return false
	}
	emit(audit.DecisionDeny, http.StatusAccepted, "pending_confirmation:"+confID)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"error":           map[string]any{"code": "pending_confirmation", "message": "owner approval required for this command"},
		"confirmation_id": confID,
		"retry_with":      ConfirmationIDHeader,
	})
	return true
}

// orDefault keeps audit operations non-empty for pre-tool rejections.
func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
