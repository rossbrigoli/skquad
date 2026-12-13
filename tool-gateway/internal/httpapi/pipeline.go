package httpapi

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/auth"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
)

// Steps shared by the governed handlers (kill switch, boundary fence,
// authn, body cap, grant lookup, driver error mapping). Each handler
// still spells out its own order; these helpers only remove the copies.

// Wire strings the governed handlers share.
const (
	headerAgentID = "X-Skquad-Agent-ID"

	msgKillSwitch        = "tool gateway is disabled by kill switch"
	msgBlockedByPolicy   = "blocked by policy"
	msgInvalidResourceID = "invalid resource id"
	msgBodyReadFailed    = "failed reading request body"
	msgBodyTooLarge      = "request body exceeds limit"

	auditBodyReadError   = "body read error"
	auditPayloadTooLarge = "payload too large"
)

// emitFunc records one audit event for the call in progress.
type emitFunc func(decision string, code int, detail string)

// callAudit is the audit context of one governed call. Handlers update
// agentID, resource and operation as they learn them; every event
// carries the values current when it is emitted.
type callAudit struct {
	s         *Server
	start     time.Time
	reqID     string
	agentID   string
	resource  string
	operation string
	// detail, when set, rewrites the detail of every event (mcp audits
	// a JSON object of the tool, args size and reason).
	detail func(string) string
}

func (s *Server) newCallAudit(resource, operation string) *callAudit {
	return &callAudit{s: s, start: time.Now(), reqID: newRequestID(), resource: resource, operation: operation}
}

func (c *callAudit) emit(decision string, code int, detail string) {
	if c.detail != nil {
		detail = c.detail(detail)
	}
	c.s.deps.Audit.Emit(audit.Event{
		Timestamp:  time.Now(),
		RequestID:  c.reqID,
		AgentID:    c.agentID,
		Resource:   c.resource,
		Operation:  c.operation,
		Decision:   decision,
		StatusCode: code,
		LatencyMS:  time.Since(c.start).Milliseconds(),
		Detail:     detail,
	})
}

// validResourceID reports whether a path-supplied resource id is one
// non-traversing path segment.
func validResourceID(id string) bool {
	return id != "" && !strings.ContainsAny(id, "/\\") && id != "." && id != ".."
}

// writeBadResourceID refuses a call addressed to an invalid resource id.
func writeBadResourceID(w http.ResponseWriter, emit emitFunc) {
	emit(audit.DecisionDeny, http.StatusBadRequest, "bad_resource_id")
	writeError(w, http.StatusBadRequest, "bad_request", msgInvalidResourceID)
}

// gatewayOpen runs steps 0 and 0b: the kill switch, then the boundary
// fence (see fenceApplied). It writes the refusal and returns false
// when dispatch must not happen.
func (s *Server) gatewayOpen(w http.ResponseWriter, r *http.Request, emit emitFunc) bool {
	if s.deps.Enabled != nil && !s.deps.Enabled.Load() {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, "kill_switch")
		writeError(w, http.StatusServiceUnavailable, "gateway_disabled", msgKillSwitch)
		return false
	}
	if !s.fenceApplied(r.Context()) {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, errBoundaryUnconfirmed)
		writeError(w, http.StatusServiceUnavailable, errBoundaryUnconfirmed, msgBoundaryUnconfirmed)
		return false
	}
	return true
}

// authenticate runs step 1 (credential verified against the CP-delivered
// hash; the policy lookup inside is fail-closed) for the given wire form
// and records the agent on the audit context. It writes the refusal and
// returns nil on failure.
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request, c *callAudit, agentID, authorization string, basicChallenge bool) *auth.AgentPrincipal {
	principal, err := auth.Middleware(r.Context(), s.deps.Policy, agentID, authorization)
	if err != nil {
		writeAuthFailure(w, err, c.emit, basicChallenge)
		return nil
	}
	c.agentID = principal.AgentID
	return principal
}

// authenticateHeaders is authenticate for the standard gateway form:
// X-Skquad-Agent-ID plus a Bearer Authorization header.
func (s *Server) authenticateHeaders(w http.ResponseWriter, r *http.Request, c *callAudit) *auth.AgentPrincipal {
	return s.authenticate(w, r, c, r.Header.Get(headerAgentID), r.Header.Get("Authorization"), false)
}

// readCappedBody runs step 2: read the body, refusing it past
// MaxBodyBytes. It writes the refusal and returns false on failure.
func (s *Server) readCappedBody(w http.ResponseWriter, r *http.Request, emit emitFunc) ([]byte, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, s.deps.MaxBodyBytes+1))
	if err != nil {
		emit(audit.DecisionError, http.StatusBadRequest, auditBodyReadError)
		writeError(w, http.StatusBadRequest, "bad_request", msgBodyReadFailed)
		return nil, false
	}
	if int64(len(body)) > s.deps.MaxBodyBytes {
		emit(audit.DecisionDeny, http.StatusRequestEntityTooLarge, auditPayloadTooLarge)
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", msgBodyTooLarge)
		return nil, false
	}
	return body, true
}

// findGrant returns the principal's first live grant of resource type
// typ and, when resourceID is non-empty, that resource id; nil when the
// agent holds none.
func findGrant(principal *auth.AgentPrincipal, typ, resourceID string) *policy.Grant {
	if principal.Snapshot == nil {
		return nil
	}
	grants := principal.Snapshot.Grants
	for i := range grants {
		if grants[i].ResourceType == typ && (resourceID == "" || grants[i].ResourceID == resourceID) {
			return &grants[i]
		}
	}
	return nil
}

// driverFailure says how a handler reports driver errors that are not
// policy denials.
type driverFailure struct {
	// badRequestMsg answers a "bad_request..." error with 400; empty
	// means the handler has no such mapping.
	badRequestMsg string
	// failCode and failMsg answer any other error with 502.
	failCode, failMsg string
	// failDetail is the 502 audit detail; empty records err.Error().
	failDetail string
}

// writeDenial answers a policy denial from a driver with 403 (or code,
// for a DeniedError whose reason maps elsewhere) and reports whether err
// was one.
func writeDenial(w http.ResponseWriter, err error, emit emitFunc, codeFor func(reason string) int) bool {
	var denied *drivers.DeniedError
	if errors.As(err, &denied) {
		code := http.StatusForbidden
		if codeFor != nil {
			code = codeFor(denied.Reason)
		}
		emit(audit.DecisionDeny, code, denied.Reason)
		writeError(w, code, "denied", denied.Reason)
		return true
	}
	if errors.Is(err, drivers.ErrDenied) {
		emit(audit.DecisionDeny, http.StatusForbidden, "denied")
		writeError(w, http.StatusForbidden, "denied", msgBlockedByPolicy)
		return true
	}
	return false
}

// writeDriverFailure maps a non-denial driver error per f. Upstream
// detail goes to the audit only, never to the client.
func writeDriverFailure(w http.ResponseWriter, err error, emit emitFunc, f driverFailure) {
	if f.badRequestMsg != "" && strings.HasPrefix(err.Error(), "bad_request") {
		emit(audit.DecisionDeny, http.StatusBadRequest, "bad_request")
		writeError(w, http.StatusBadRequest, "bad_request", f.badRequestMsg)
		return
	}
	detail := f.failDetail
	if detail == "" {
		detail = err.Error()
	}
	emit(audit.DecisionError, http.StatusBadGateway, detail)
	writeError(w, http.StatusBadGateway, f.failCode, f.failMsg)
}

// writeDriverResponse audits the allowed call, reports usage against its
// grant (when there is one) and writes the driver's response.
func (s *Server) writeDriverResponse(w http.ResponseWriter, resp *drivers.Response, c *callAudit, grant *policy.Grant) {
	code := resp.StatusCode
	if code == 0 {
		code = http.StatusOK
	}
	c.emit(audit.DecisionAllow, code, "")
	if grant != nil {
		s.reportUsage(c.agentID, grant)
	}
	writeJSON(w, code, resp.Body)
}

// driverOrNotFound returns the named driver, or answers 404 when it is
// not registered.
func (s *Server) driverOrNotFound(w http.ResponseWriter, emit emitFunc, name string) (drivers.Driver, bool) {
	drv, ok := s.deps.Drivers[name]
	if !ok {
		emit(audit.DecisionError, http.StatusNotFound, "no "+name+" driver")
		writeError(w, http.StatusNotFound, "not_found", "no "+name+" driver registered")
	}
	return drv, ok
}
