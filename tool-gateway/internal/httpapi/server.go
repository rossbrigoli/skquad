// Package httpapi wires the tool-gateway request pipeline:
//
//	kill switch -> boundary fence -> authn -> policy lookup -> driver dispatch -> audit emit
//
// The boundary fence gate (S-364 follow-up) refuses every tool dispatch
// with 503 boundary_unconfirmed while the cached boundary verifier result
// is not applied. /readyz already takes the pod out of the Service, but a
// keep-alive connection or a client dialling the pod IP directly would
// otherwise still be served. Health, readiness and verify-boundary stay
// ungated.
//
// Endpoints:
//
//	GET  /healthz                 liveness (process up)
//	GET  /readyz                  fail-closed readiness: CP policy path proven
//	                              reachable at least once AND boundary fence
//	                              confirmed; otherwise 503
//	GET  /internal/verify-boundary  cached boundary fence state (S-364)
//	POST /internal/mcp/enumerate  CP-only upstream MCP tool enumeration (TG-5 B1)
//	POST /v1/echo                 pipeline-proving driver
package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rossbrigoli/skquad/tool-gateway/internal/audit"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/auth"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/boundary"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/drivers/git"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/policy"
	"github.com/rossbrigoli/skquad/tool-gateway/internal/usage"
)

// Deps are the server's collaborators, injected for testability.
type Deps struct {
	Policy       policy.Lookup
	PolicyClient *policy.Client    // optional: for readiness reachability signal
	Boundary     boundary.Verifier // gates /readyz and every dispatch; Verify must be a cached read (no I/O); nil = fail closed
	Audit        audit.Emitter
	Enabled      *atomic.Bool // kill switch; false => refuse all non-health traffic
	Drivers      map[string]drivers.Driver
	// StreamDrivers holds streaming proxy drivers (TG-4b git) that
	// own the response wire; the pipeline runs kill switch/authn/grant
	// lookup, then hands the raw ResponseWriter over.
	StreamDrivers map[string]drivers.StreamingDriver
	// MaxBodyBytes caps request payloads read by drivers.
	MaxBodyBytes int64
	// InternalToken is the shared secret trusted-internal callers
	// (the control-plane) must present on /internal/* endpoints via
	// X-Skquad-Internal-Token (or Authorization: Bearer). Empty =
	// those endpoints are disabled (fail-closed). TG-5 slice B1.
	InternalToken string
	// Confirmation is the CP confirmation gate client (TG-8 slice C2).
	// Required for gated grants: a gated dispatch with no client wired
	// fails closed (503 confirmation_unavailable). Ungated grants never
	// touch it.
	Confirmation ConfirmationClient
	// Usage reports executed resource calls to the CP for per-resource
	// metering (S-269). Optional: nil disables reporting. Best-effort
	// by contract — a failed report never affects the governed call.
	Usage usage.Reporter
}

// Server implements http.Handler for the gateway.
type Server struct {
	deps Deps
	mux  *http.ServeMux
}

// healthzPaths are exempt from the kill switch.
var healthzPaths = map[string]bool{
	"/healthz":                  true,
	"/readyz":                   true,
	"/internal/verify-boundary": true,
}

func New(deps Deps) *Server {
	if deps.Audit == nil {
		deps.Audit = audit.NopEmitter{}
	}
	if deps.MaxBodyBytes == 0 {
		deps.MaxBodyBytes = 1 << 20 // 1 MiB default cap for TG-1
	}
	if deps.Boundary == nil {
		deps.Boundary = boundary.NoneVerifier{} // fail closed
	}
	s := &Server{deps: deps, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /readyz", s.handleReadyz)
	s.mux.HandleFunc("GET /internal/verify-boundary", s.handleVerifyBoundary)
	s.mux.HandleFunc("POST /v1/echo", s.handleEcho)
	s.mux.HandleFunc("POST /v1/web/fetch", s.handleWebFetch)
	s.mux.HandleFunc("POST /v1/rest/{resourceID}", s.handleRestCall)
	// TG-5 slice A: MCP streamable-HTTP tool call (agent-facing body
	// {tool, arguments}). Trailing /call keeps the verb explicit and
	// mirrors the rest resource addressing by id.
	s.mux.HandleFunc("POST /v1/mcp/{resourceID}/call", s.handleMCPCall)
	// MIG-6 (S-312): agent-facing ssh tool dispatch (ssh_exec first slice).
	s.mux.HandleFunc("POST /v1/ssh/{resourceID}", s.handleSSHCall)
	// TG-5 slice B1: CP-facing enumeration of an upstream MCP server
	// (registration-time tool snapshot + drift hash). Internal-only:
	// requires the shared internal token, never agent-facing.
	s.mux.HandleFunc("POST /internal/mcp/enumerate", s.handleMCPEnumerate)
	// TG-4b: git smart-HTTP proxy (clone/fetch/push). GET and POST,
	// trailing path is "<org>/<repo>.git/<service>" (+ query).
	s.mux.HandleFunc("GET /git/{resourceID}/{trailing...}", s.handleGitProxy)
	s.mux.HandleFunc("POST /git/{resourceID}/{trailing...}", s.handleGitProxy)
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// handleReadyz implements the fail-closed launch gate: ready only when
// (i) the CP policy path has been proven reachable and (ii) the boundary
// verifier confirms the fence. Any unknown state is NOT ready.
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	cpReachable := s.deps.PolicyClient != nil && s.deps.PolicyClient.Reachable()
	fence := s.deps.Boundary.Verify(r.Context())
	status := map[string]any{
		"cp_policy_reachable": cpReachable,
		"fence_applied":       fence.Applied,
		"verifier":            fence.Verifier,
	}
	if cpReachable && fence.Applied {
		writeJSON(w, http.StatusOK, appendReason(status, "ready"))
		return
	}
	var reasons []string
	if !cpReachable {
		reasons = append(reasons, "control-plane policy path not yet reachable")
	}
	if !fence.Applied {
		reasons = append(reasons, "network boundary fence not confirmed")
	}
	writeJSON(w, http.StatusServiceUnavailable, appendReason(status, strings.Join(reasons, "; ")))
}

func appendReason(m map[string]any, reason string) map[string]any {
	m["reason"] = reason
	return m
}

func (s *Server) handleVerifyBoundary(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.deps.Boundary.Verify(r.Context()))
}

// Boundary gate response (S-364 follow-up). The message is fixed: the
// fence detail (canary, last error) is available on the ungated
// /internal/verify-boundary endpoint, not echoed to tool callers.
const (
	errBoundaryUnconfirmed = "boundary_unconfirmed"
	msgBoundaryUnconfirmed = "network boundary fence not confirmed; tool dispatch refused"
)

// fenceApplied gates every tool dispatch handler (right after the kill
// switch) on the boundary verifier: no dispatch while the egress fence is
// unconfirmed, even on a kept-alive or direct-to-pod-IP connection that
// readiness cannot take away. It reads the cached result and does no
// I/O: ProbeVerifier.Verify is a mutex-guarded read of the background
// probe's result, and the static/none verifiers return constants.
func (s *Server) fenceApplied(ctx context.Context) bool {
	return s.deps.Boundary.Verify(ctx).Applied
}

// handleEcho runs the full pipeline for the echo driver.
func (s *Server) handleEcho(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := newRequestID()
	resource := "echo"
	operation := "echo"
	agentID := ""

	emit := func(decision string, code int, detail string) {
		s.deps.Audit.Emit(audit.Event{
			Timestamp:  time.Now(),
			RequestID:  reqID,
			AgentID:    agentID,
			Resource:   resource,
			Operation:  operation,
			Decision:   decision,
			StatusCode: code,
			LatencyMS:  time.Since(start).Milliseconds(),
			Detail:     detail,
		})
	}

	// 0. Kill switch.
	if s.deps.Enabled != nil && !s.deps.Enabled.Load() {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, "kill_switch")
		writeError(w, http.StatusServiceUnavailable, "gateway_disabled", "tool gateway is disabled by kill switch")
		return
	}

	// 0b. Boundary fence (see fenceApplied).
	if !s.fenceApplied(r.Context()) {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, errBoundaryUnconfirmed)
		writeError(w, http.StatusServiceUnavailable, errBoundaryUnconfirmed, msgBoundaryUnconfirmed)
		return
	}

	// 1. Authn (credential verified against CP-delivered hash; policy
	//    lookup happens inside and is fail-closed).
	principal, err := auth.Middleware(r.Context(), s.deps.Policy,
		r.Header.Get("X-Skquad-Agent-ID"), r.Header.Get("Authorization"))
	if err != nil {
		writeAuthFailure(w, err, emit, false)
		return
	}
	agentID = principal.AgentID

	// 2. Read + cap body.
	body, err := io.ReadAll(io.LimitReader(r.Body, s.deps.MaxBodyBytes+1))
	if err != nil {
		emit(audit.DecisionError, http.StatusBadRequest, "body read error")
		writeError(w, http.StatusBadRequest, "bad_request", "failed reading request body")
		return
	}
	if int64(len(body)) > s.deps.MaxBodyBytes {
		emit(audit.DecisionDeny, http.StatusRequestEntityTooLarge, "payload too large")
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds limit")
		return
	}

	// 3. Driver dispatch.
	drv, ok := s.deps.Drivers[resource]
	if !ok {
		emit(audit.DecisionError, http.StatusNotFound, "no driver")
		writeError(w, http.StatusNotFound, "not_found", "no driver registered")
		return
	}
	resp, err := drv.Handle(r.Context(), &drivers.Request{
		Agent:     principal,
		Resource:  resource,
		Operation: operation,
		Payload:   body,
	})
	if err != nil {
		emit(audit.DecisionError, http.StatusBadGateway, err.Error())
		writeError(w, http.StatusBadGateway, "driver_error", "driver failed")
		return
	}

	// 4. Audit allow + respond.
	code := resp.StatusCode
	if code == 0 {
		code = http.StatusOK
	}
	emit(audit.DecisionAllow, code, "")
	writeJSON(w, code, resp.Body)
}

// reportUsage fires a best-effort per-resource usage report for one
// executed (governed-allowed) call (S-269). The POST runs on a
// detached goroutine with its own timeout so request cancellation
// cannot drop the report and telemetry latency/errors never leak into
// the governed path. The CP computes cost from the resource's metered
// flag (non-metered ⇒ explicit zero); the gateway never prices.
func (s *Server) reportUsage(agentID string, grant *policy.Grant) {
	if s.deps.Usage == nil || grant == nil || grant.ResourceID == "" {
		return
	}
	rep := usage.Report{
		Timestamp:    time.Now().UTC(),
		AgentID:      agentID,
		ResourceID:   grant.ResourceID,
		ResourceType: grant.ResourceType,
		Count:        1,
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.deps.Usage.Report(ctx, rep)
	}()
}

// handleWebFetch runs the pipeline for the TG-3 `web` driver:
// kill switch → authn → body cap → grant lookup (resource_type=web) →
// driver dispatch → audit. Denials map to 403 with a client-safe
// reason; upstream failures map to 502 fetch_failed (never echoing
// internal detail).
func (s *Server) handleWebFetch(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := newRequestID()
	resource := "web"
	operation := "fetch"
	agentID := ""

	emit := func(decision string, code int, detail string) {
		s.deps.Audit.Emit(audit.Event{
			Timestamp:  time.Now(),
			RequestID:  reqID,
			AgentID:    agentID,
			Resource:   resource,
			Operation:  operation,
			Decision:   decision,
			StatusCode: code,
			LatencyMS:  time.Since(start).Milliseconds(),
			Detail:     detail,
		})
	}

	// 0. Kill switch.
	if s.deps.Enabled != nil && !s.deps.Enabled.Load() {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, "kill_switch")
		writeError(w, http.StatusServiceUnavailable, "gateway_disabled", "tool gateway is disabled by kill switch")
		return
	}

	// 0b. Boundary fence (see fenceApplied).
	if !s.fenceApplied(r.Context()) {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, errBoundaryUnconfirmed)
		writeError(w, http.StatusServiceUnavailable, errBoundaryUnconfirmed, msgBoundaryUnconfirmed)
		return
	}

	// 1. Authn.
	principal, err := auth.Middleware(r.Context(), s.deps.Policy,
		r.Header.Get("X-Skquad-Agent-ID"), r.Header.Get("Authorization"))
	if err != nil {
		writeAuthFailure(w, err, emit, false)
		return
	}
	agentID = principal.AgentID

	// 2. Read + cap body.
	body, err := io.ReadAll(io.LimitReader(r.Body, s.deps.MaxBodyBytes+1))
	if err != nil {
		emit(audit.DecisionError, http.StatusBadRequest, "body read error")
		writeError(w, http.StatusBadRequest, "bad_request", "failed reading request body")
		return
	}
	if int64(len(body)) > s.deps.MaxBodyBytes {
		emit(audit.DecisionDeny, http.StatusRequestEntityTooLarge, "payload too large")
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds limit")
		return
	}

	// 3. Grant lookup: the agent must hold a live grant to a `web`
	// resource. First match wins (the CP surfaces live grants only).
	var grant *policy.Grant
	if principal.Snapshot != nil {
		for i := range principal.Snapshot.Grants {
			if principal.Snapshot.Grants[i].ResourceType == "web" {
				grant = &principal.Snapshot.Grants[i]
				break
			}
		}
	}
	if grant == nil {
		resource = "web:none"
		emit(audit.DecisionDeny, http.StatusForbidden, "no_web_grant")
		writeError(w, http.StatusForbidden, "no_grant", "agent has no grant to a web resource")
		return
	}
	resource = grant.ResourceID

	// 3b. TG-8 §C confirmation gate (before driver dispatch).
	gateCtx, proceed := s.confirmationGate(w, r, reqID, agentID, grant, operation, operation, body)
	if !proceed {
		return
	}

	// 4. Driver dispatch.
	drv, ok := s.deps.Drivers["web"]
	if !ok {
		emit(audit.DecisionError, http.StatusNotFound, "no web driver")
		writeError(w, http.StatusNotFound, "not_found", "no web driver registered")
		return
	}
	resp, err := drv.Handle(gateCtx, &drivers.Request{
		Agent:          principal,
		Resource:       grant.ResourceID,
		Operation:      operation,
		Payload:        body,
		Grant:          grant,
		ConfirmationID: strings.TrimSpace(r.Header.Get(ConfirmationIDHeader)),
	})
	if err != nil {
		var denied *drivers.DeniedError
		if errors.As(err, &denied) {
			emit(audit.DecisionDeny, http.StatusForbidden, denied.Reason)
			writeError(w, http.StatusForbidden, "denied", denied.Reason)
			return
		}
		if errors.Is(err, drivers.ErrDenied) {
			emit(audit.DecisionDeny, http.StatusForbidden, "denied")
			writeError(w, http.StatusForbidden, "denied", "blocked by policy")
			return
		}
		if strings.HasPrefix(err.Error(), "bad_request") {
			emit(audit.DecisionDeny, http.StatusBadRequest, "bad_request")
			writeError(w, http.StatusBadRequest, "bad_request", "invalid fetch request")
			return
		}
		emit(audit.DecisionError, http.StatusBadGateway, err.Error())
		writeError(w, http.StatusBadGateway, "fetch_failed", "fetch failed (blocked by network policy or unreachable target)")
		return
	}

	code := resp.StatusCode
	if code == 0 {
		code = http.StatusOK
	}
	emit(audit.DecisionAllow, code, "")
	s.reportUsage(agentID, grant)
	writeJSON(w, code, resp.Body)
}

// handleRestCall runs the pipeline for the TG-4 `rest` driver:
// kill switch → authn → body cap → grant lookup (typed rest resource
// addressed by id) → driver dispatch → audit. The resource id comes
// from the URL path and must match one of the agent's live rest grants;
// the driver then enforces method/path/header/cap/egress policy from
// the folded ceiling ∧ constraints. Denials map to 403 with a
// client-safe reason; upstream failures map to 502 rest_failed (never
// echoing internal detail).
func (s *Server) handleRestCall(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := newRequestID()
	resourceID := strings.TrimSpace(r.PathValue("resourceID"))
	if resourceID == "" || strings.ContainsAny(resourceID, "/\\") || resourceID == "." || resourceID == ".." {
		s.deps.Audit.Emit(audit.Event{
			Timestamp: time.Now(), RequestID: reqID, Resource: "rest:" + resourceID,
			Operation: "rest_call", Decision: audit.DecisionDeny,
			StatusCode: http.StatusBadRequest, Detail: "bad_resource_id",
		})
		writeError(w, http.StatusBadRequest, "bad_request", "invalid resource id")
		return
	}
	operation := "rest_call"
	agentID := ""
	resource := "rest:" + resourceID

	emit := func(decision string, code int, detail string) {
		s.deps.Audit.Emit(audit.Event{
			Timestamp:  time.Now(),
			RequestID:  reqID,
			AgentID:    agentID,
			Resource:   resource,
			Operation:  operation,
			Decision:   decision,
			StatusCode: code,
			LatencyMS:  time.Since(start).Milliseconds(),
			Detail:     detail,
		})
	}

	// 0. Kill switch.
	if s.deps.Enabled != nil && !s.deps.Enabled.Load() {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, "kill_switch")
		writeError(w, http.StatusServiceUnavailable, "gateway_disabled", "tool gateway is disabled by kill switch")
		return
	}

	// 0b. Boundary fence (see fenceApplied).
	if !s.fenceApplied(r.Context()) {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, errBoundaryUnconfirmed)
		writeError(w, http.StatusServiceUnavailable, errBoundaryUnconfirmed, msgBoundaryUnconfirmed)
		return
	}

	// 1. Authn.
	principal, err := auth.Middleware(r.Context(), s.deps.Policy,
		r.Header.Get("X-Skquad-Agent-ID"), r.Header.Get("Authorization"))
	if err != nil {
		writeAuthFailure(w, err, emit, false)
		return
	}
	agentID = principal.AgentID

	// 2. Read + cap body.
	body, err := io.ReadAll(io.LimitReader(r.Body, s.deps.MaxBodyBytes+1))
	if err != nil {
		emit(audit.DecisionError, http.StatusBadRequest, "body read error")
		writeError(w, http.StatusBadRequest, "bad_request", "failed reading request body")
		return
	}
	if int64(len(body)) > s.deps.MaxBodyBytes {
		emit(audit.DecisionDeny, http.StatusRequestEntityTooLarge, "payload too large")
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds limit")
		return
	}

	// 3. Grant lookup: the agent must hold a live grant to THIS rest
	// resource (id-addressed, unlike the singleton web resource).
	var grant *policy.Grant
	if principal.Snapshot != nil {
		for i := range principal.Snapshot.Grants {
			g := principal.Snapshot.Grants[i]
			if g.ResourceType == "rest" && g.ResourceID == resourceID {
				grant = &principal.Snapshot.Grants[i]
				break
			}
		}
	}
	if grant == nil {
		emit(audit.DecisionDeny, http.StatusForbidden, "no_rest_grant")
		writeError(w, http.StatusForbidden, "no_grant", "agent has no grant to this rest resource")
		return
	}

	// 3b. TG-8 §C confirmation gate (before driver dispatch).
	gateCtx, proceed := s.confirmationGate(w, r, reqID, agentID, grant, operation, operation, body)
	if !proceed {
		return
	}

	// 4. Driver dispatch.
	drv, ok := s.deps.Drivers["rest"]
	if !ok {
		emit(audit.DecisionError, http.StatusNotFound, "no rest driver")
		writeError(w, http.StatusNotFound, "not_found", "no rest driver registered")
		return
	}
	resp, err := drv.Handle(gateCtx, &drivers.Request{
		Agent:          principal,
		Resource:       grant.ResourceID,
		Operation:      operation,
		Payload:        body,
		Grant:          grant,
		ConfirmationID: strings.TrimSpace(r.Header.Get(ConfirmationIDHeader)),
	})
	if err != nil {
		var denied *drivers.DeniedError
		if errors.As(err, &denied) {
			emit(audit.DecisionDeny, http.StatusForbidden, denied.Reason)
			writeError(w, http.StatusForbidden, "denied", denied.Reason)
			return
		}
		if errors.Is(err, drivers.ErrDenied) {
			emit(audit.DecisionDeny, http.StatusForbidden, "denied")
			writeError(w, http.StatusForbidden, "denied", "blocked by policy")
			return
		}
		if strings.HasPrefix(err.Error(), "bad_request") {
			emit(audit.DecisionDeny, http.StatusBadRequest, "bad_request")
			writeError(w, http.StatusBadRequest, "bad_request", "invalid rest request")
			return
		}
		emit(audit.DecisionError, http.StatusBadGateway, err.Error())
		writeError(w, http.StatusBadGateway, "rest_failed", "rest call failed (blocked by policy or unreachable target)")
		return
	}

	code := resp.StatusCode
	if code == 0 {
		code = http.StatusOK
	}
	emit(audit.DecisionAllow, code, "")
	s.reportUsage(agentID, grant)
	writeJSON(w, code, resp.Body)
}

// handleMCPCall runs the pipeline for the TG-5 slice A `mcp` driver:
// kill switch → authn → body cap → grant lookup (typed mcp resource
// addressed by id) → driver dispatch → audit. The audit records the
// tool name and serialized args SIZE (never args values, never the
// credential). Driver denials map to 403 except "args_too_large"
// which maps to 413; upstream/transport failures map to 502
// mcp_failed (never echoing internal detail).
func (s *Server) handleMCPCall(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := newRequestID()
	resourceID := strings.TrimSpace(r.PathValue("resourceID"))
	resource := "mcp:" + resourceID
	operation := "mcp_call"
	agentID := ""
	toolName := ""
	argsBytes := 0

	emit := func(decision string, code int, detail string) {
		payload := map[string]any{}
		if toolName != "" {
			payload["tool"] = toolName
		}
		if argsBytes > 0 {
			payload["args_bytes"] = argsBytes
		}
		if detail != "" {
			payload["reason"] = detail
		}
		detailJSON := ""
		if len(payload) > 0 {
			if b, err := json.Marshal(payload); err == nil {
				detailJSON = string(b)
			}
		}
		s.deps.Audit.Emit(audit.Event{
			Timestamp:  time.Now(),
			RequestID:  reqID,
			AgentID:    agentID,
			Resource:   resource,
			Operation:  operation,
			Decision:   decision,
			StatusCode: code,
			LatencyMS:  time.Since(start).Milliseconds(),
			Detail:     detailJSON,
		})
	}

	if resourceID == "" || strings.ContainsAny(resourceID, "/\\") || resourceID == "." || resourceID == ".." {
		emit(audit.DecisionDeny, http.StatusBadRequest, "bad_resource_id")
		writeError(w, http.StatusBadRequest, "bad_request", "invalid resource id")
		return
	}

	// 0. Kill switch.
	if s.deps.Enabled != nil && !s.deps.Enabled.Load() {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, "kill_switch")
		writeError(w, http.StatusServiceUnavailable, "gateway_disabled", "tool gateway is disabled by kill switch")
		return
	}

	// 0b. Boundary fence (see fenceApplied).
	if !s.fenceApplied(r.Context()) {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, errBoundaryUnconfirmed)
		writeError(w, http.StatusServiceUnavailable, errBoundaryUnconfirmed, msgBoundaryUnconfirmed)
		return
	}

	// 1. Authn.
	principal, err := auth.Middleware(r.Context(), s.deps.Policy,
		r.Header.Get("X-Skquad-Agent-ID"), r.Header.Get("Authorization"))
	if err != nil {
		writeAuthFailure(w, err, emit, false)
		return
	}
	agentID = principal.AgentID

	// 2. Read + cap body.
	body, err := io.ReadAll(io.LimitReader(r.Body, s.deps.MaxBodyBytes+1))
	if err != nil {
		emit(audit.DecisionError, http.StatusBadRequest, "body read error")
		writeError(w, http.StatusBadRequest, "bad_request", "failed reading request body")
		return
	}
	if int64(len(body)) > s.deps.MaxBodyBytes {
		emit(audit.DecisionDeny, http.StatusRequestEntityTooLarge, "payload too large")
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds limit")
		return
	}

	// Extract the tool name + args size for the audit BEFORE dispatch
	// (denied calls must still say what was attempted). Lenient: the
	// driver performs the strict validation; a malformed body here
	// just audits empty fields.
	var auditIn struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(body, &auditIn); err == nil {
		toolName = auditIn.Tool
		argsBytes = len(auditIn.Arguments)
	}

	// 3. Grant lookup: the agent must hold a live grant to THIS mcp
	// resource (id-addressed, same posture as rest/git).
	var grant *policy.Grant
	if principal.Snapshot != nil {
		for i := range principal.Snapshot.Grants {
			g := principal.Snapshot.Grants[i]
			if g.ResourceType == "mcp" && g.ResourceID == resourceID {
				grant = &principal.Snapshot.Grants[i]
				break
			}
		}
	}
	if grant == nil {
		emit(audit.DecisionDeny, http.StatusForbidden, "no_mcp_grant")
		writeError(w, http.StatusForbidden, "no_grant", "agent has no grant to this mcp resource")
		return
	}

	// 3b. TG-8 §C confirmation gate. The confirmation tool identity is
	// the MCP tool name (falls back to the operation when the body was
	// unparseable — the driver will reject it anyway).
	confirmTool := toolName
	if confirmTool == "" {
		confirmTool = operation
	}
	gateCtx, proceed := s.confirmationGate(w, r, reqID, agentID, grant, operation, confirmTool, body)
	if !proceed {
		return
	}

	// 4. Driver dispatch. A grant whose config (or ceiling) declares
	// `driver: "browser"` routes to the TG-6 browser driver (session
	// brokering); everything else keeps the plain mcp driver.
	driverName := "mcp"
	if grantRequestsBrowserDriver(grant) {
		driverName = "browser"
	}
	drv, ok := s.deps.Drivers[driverName]
	if !ok {
		emit(audit.DecisionError, http.StatusNotFound, "no "+driverName+" driver")
		writeError(w, http.StatusNotFound, "not_found", "no "+driverName+" driver registered")
		return
	}
	resp, err := drv.Handle(gateCtx, &drivers.Request{
		Agent:          principal,
		Resource:       grant.ResourceID,
		Operation:      operation,
		Payload:        body,
		Grant:          grant,
		ConfirmationID: strings.TrimSpace(r.Header.Get(ConfirmationIDHeader)),
	})
	if err != nil {
		// S-375: the agent's browser pod is not reachable yet (starting,
		// scaled to zero, or quota-blocked). Retryable; the message does
		// not promise the browser is coming.
		var unavailable *drivers.UnavailableError
		if errors.As(err, &unavailable) {
			emit(audit.DecisionError, http.StatusServiceUnavailable, unavailable.Reason)
			if secs := int(unavailable.RetryAfter / time.Second); secs > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(secs))
			}
			writeError(w, http.StatusServiceUnavailable, unavailable.Reason, "the agent's browser is not ready; retry shortly")
			return
		}
		var denied *drivers.DeniedError
		if errors.As(err, &denied) {
			code := http.StatusForbidden
			if denied.Reason == "args_too_large" {
				code = http.StatusRequestEntityTooLarge
			}
			emit(audit.DecisionDeny, code, denied.Reason)
			writeError(w, code, "denied", denied.Reason)
			return
		}
		if errors.Is(err, drivers.ErrDenied) {
			emit(audit.DecisionDeny, http.StatusForbidden, "denied")
			writeError(w, http.StatusForbidden, "denied", "blocked by policy")
			return
		}
		if strings.HasPrefix(err.Error(), "bad_request") {
			emit(audit.DecisionDeny, http.StatusBadRequest, "bad_request")
			writeError(w, http.StatusBadRequest, "bad_request", "invalid mcp call request")
			return
		}
		emit(audit.DecisionError, http.StatusBadGateway, "mcp_failed")
		writeError(w, http.StatusBadGateway, "mcp_failed", "mcp call failed (blocked by policy or unreachable target)")
		return
	}

	code := resp.StatusCode
	if code == 0 {
		code = http.StatusOK
	}
	emit(audit.DecisionAllow, code, "")
	s.reportUsage(agentID, grant)
	writeJSON(w, code, resp.Body)
}

// grantRequestsBrowserDriver reports whether an mcp-typed grant opts
// into the TG-6 browser driver via `driver: "browser"` in its config
// (registration layer) or ceiling. Lenient: malformed layers simply
// don't select the browser driver (the plain mcp driver will then
// fail its own policy validation — no silent widening).
func grantRequestsBrowserDriver(grant *policy.Grant) bool {
	if grant == nil {
		return false
	}
	for _, raw := range []json.RawMessage{grant.Config, grant.Ceiling} {
		if len(raw) == 0 {
			continue
		}
		var probe struct {
			Driver string `json:"driver"`
		}
		if err := json.Unmarshal(raw, &probe); err == nil && strings.EqualFold(strings.TrimSpace(probe.Driver), "browser") {
			return true
		}
	}
	return false
}

// gitProxyCredentials extracts (agentID, authorization) for a git
// smart-HTTP request to the proxy. The explicit X-Skquad-Agent-ID +
// Bearer form wins whenever the header is present; otherwise HTTP Basic
// is mapped onto the gateway form (username -> agent id, password ->
// Bearer token). Returns empty strings when neither form is usable so
// auth.Middleware produces the typed missing-credential error.
func gitProxyCredentials(r *http.Request) (string, string) {
	if id := strings.TrimSpace(r.Header.Get("X-Skquad-Agent-ID")); id != "" {
		return id, r.Header.Get("Authorization")
	}
	user, pass, ok := r.BasicAuth()
	if !ok {
		return "", ""
	}
	user = strings.TrimSpace(user)
	if user == "" || pass == "" {
		return "", ""
	}
	return user, "Bearer " + pass
}

// handleGitProxy runs the pipeline for the TG-4b `git` driver:
// kill switch → authn → grant lookup (typed git resource addressed
// by id) → streaming dispatch. The body is NEVER read into memory
// here - the driver streams it straight to the upstream (packfiles).
// The driver owns the response wire after the grant check; denials
// before that map to 403 with a client-safe reason, parse failures
// to 400, upstream failures to 502. Audit records repo/service and,
// for pushes, the refs advanced/rejected (never credentials).
func (s *Server) handleGitProxy(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := newRequestID()
	resourceID := strings.TrimSpace(r.PathValue("resourceID"))
	resource := "git:" + resourceID
	operation := "git"
	agentID := ""

	emit := func(decision string, code int, detail string) {
		s.deps.Audit.Emit(audit.Event{
			Timestamp:  time.Now(),
			RequestID:  reqID,
			AgentID:    agentID,
			Resource:   resource,
			Operation:  operation,
			Decision:   decision,
			StatusCode: code,
			LatencyMS:  time.Since(start).Milliseconds(),
			Detail:     detail,
		})
	}

	if resourceID == "" || strings.ContainsAny(resourceID, "/\\") || resourceID == "." || resourceID == ".." {
		emit(audit.DecisionDeny, http.StatusBadRequest, "bad_resource_id")
		writeError(w, http.StatusBadRequest, "bad_request", "invalid resource id")
		return
	}

	// 0. Kill switch.
	if s.deps.Enabled != nil && !s.deps.Enabled.Load() {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, "kill_switch")
		writeError(w, http.StatusServiceUnavailable, "gateway_disabled", "tool gateway is disabled by kill switch")
		return
	}

	// 0b. Boundary fence (see fenceApplied).
	if !s.fenceApplied(r.Context()) {
		emit(audit.DecisionDeny, http.StatusServiceUnavailable, errBoundaryUnconfirmed)
		writeError(w, http.StatusServiceUnavailable, errBoundaryUnconfirmed, msgBoundaryUnconfirmed)
		return
	}

	// 1. Authn. Raw git clients can only present HTTP Basic, so the git
	// proxy accepts the gateway identity in either wire form:
	//   - X-Skquad-Agent-ID + "Bearer <credential>" (gateway standard), or
	//   - Basic with username = agent id, password = the agent's own
	//     gateway credential (what the in-pod git credential helper
	//     emits, so a plain `git push` in a task-subagent runs under the
	//     agent's identity). The upstream PAT is injected server-side by
	//     the driver and never exists in the pod.
	gitAgentID, gitAuthHeader := gitProxyCredentials(r)
	principal, err := auth.Middleware(r.Context(), s.deps.Policy, gitAgentID, gitAuthHeader)
	if err != nil {
		// Raw git clients authenticate via the HTTP Basic challenge:
		// without WWW-Authenticate on the 401, git's HTTP layer never
		// attaches the credential its helper provided, so the retry
		// arrives anonymous and fails "missing agent id" even though
		// the helper answered correctly. Advertise Basic here; other
		// gateway routes keep the standard (non-Basic) 401.
		writeAuthFailure(w, err, emit, true)
		return
	}
	agentID = principal.AgentID

	// 2. Grant lookup: the agent must hold a live grant to THIS git
	// resource (id-addressed, same posture as rest).
	var grant *policy.Grant
	if principal.Snapshot != nil {
		for i := range principal.Snapshot.Grants {
			g := principal.Snapshot.Grants[i]
			if g.ResourceType == "git" && g.ResourceID == resourceID {
				grant = &principal.Snapshot.Grants[i]
				break
			}
		}
	}
	if grant == nil {
		// S-342: distinguish a STALE workspace remote (the repo is served
		// by another git resource this agent DOES hold a grant for — the
		// signature of a resource re-registration) from a plain missing
		// grant, and make the failure loud enough for the agent to
		// self-heal with `git remote set-url`.
		repo, service := gitProbeService(r.PathValue("trailing"), r.URL.Query().Get("service"))
		cand := git.FindStaleCandidate(principal.Snapshot, repo)
		if cand.ResourceID != "" {
			// Compose the exact replacement remote from the request's own
			// Host header — correct for both the in-cluster svc DNS and any
			// public route, with no extra configuration.
			scheme := "http"
			if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
				scheme = "https"
			}
			if host := r.Host; host != "" && repo != "" {
				cand.SetURL = scheme + "://" + host + "/git/" + cand.ResourceID + "/" + repo + ".git"
			}
		}
		if service == "git-receive-pack" && r.PathValue("trailing") != "" && !strings.HasSuffix(strings.Trim(r.PathValue("trailing"), "/"), "info/refs") {
			git.RenderStaleError(w, r, cand, repo, service, false)
			emit(audit.DecisionDeny, http.StatusForbidden, gitAuditDetail(&drivers.StreamResult{Service: service}, staleReason(cand)))
			return
		}
		git.RenderStaleError(w, r, cand, repo, service, true)
		emit(audit.DecisionDeny, http.StatusForbidden, staleReason(cand))
		return
	}

	// 3b. TG-8 §C confirmation gate. The git body is a streamed
	// packfile that is NEVER buffered here, so the args_hash binds the
	// trailing path ("<org>/<repo>.git/<service>") instead of payload
	// bytes — deviation documented in WORKLOG: approvals are bound to
	// the addressed repo+service, not the pack contents.
	gateCtx, proceed := s.confirmationGate(w, r, reqID, agentID, grant, operation, operation,
		[]byte(r.PathValue("trailing")))
	if !proceed {
		return
	}

	// 3c. Streaming dispatch. NOTE: no body read/cap - the driver
	// streams the packfile through (a cap here would break pushes).
	drv, ok := s.deps.StreamDrivers["git"]
	if !ok {
		emit(audit.DecisionError, http.StatusNotFound, "no git driver")
		writeError(w, http.StatusNotFound, "not_found", "no git driver registered")
		return
	}
	tw := &writeTracker{ResponseWriter: w}
	result, err := drv.ServeStream(tw, r.WithContext(gateCtx), &drivers.Request{
		Agent:     principal,
		Resource:  grant.ResourceID,
		Operation: operation,
		Grant:     grant,
		Path:      r.PathValue("trailing"),
	})
	if result != nil {
		if result.Service == "git-receive-pack" {
			operation = "git_push"
		} else if result.Service != "" {
			operation = "git_fetch"
		}
	}
	if err != nil {
		var denied *drivers.DeniedError
		switch {
		case errors.As(err, &denied):
			emit(audit.DecisionDeny, http.StatusForbidden, gitAuditDetail(result, denied.Reason))
			writeError(w, http.StatusForbidden, "denied", denied.Reason)
		case strings.HasPrefix(err.Error(), "bad_request"):
			emit(audit.DecisionDeny, http.StatusBadRequest, "bad_request")
			writeError(w, http.StatusBadRequest, "bad_request", "invalid git request")
		default:
			// The driver may have already streamed response bytes when
			// the stream broke; we cannot write an envelope then. The
			// audit still records the failure.
			emit(audit.DecisionError, http.StatusBadGateway, gitAuditDetail(result, "stream_failed"))
			if !tw.wrote {
				writeError(w, http.StatusBadGateway, "git_failed", "git proxy failed (blocked by policy or unreachable target)")
			}
		}
		return
	}

	emit(audit.DecisionAllow, result.StatusCode, gitAuditDetail(result, ""))
	s.reportUsage(agentID, grant)
}

// gitProbeService best-effort parses the trailing path of a git request
// that failed grant lookup (S-342). Unlike ParseGitPath it never errors:
// a malformed path just yields empty hints, not a different status.
func gitProbeService(trailing, queryService string) (string, string) {
	repo, service, err := git.ParseGitPath(trailing, "service="+queryService)
	if err != nil {
		return "", ""
	}
	return repo, service
}

// staleReason labels the audit detail for the S-342 denial path.
func staleReason(cand git.StaleCandidate) string {
	if cand.ResourceID != "" {
		return "git_remote_stale"
	}
	return "no_git_grant"
}

// gitAuditDetail renders the secret-free audit detail for a git
// proxy call: repo, service and (push) refs advanced/rejected.
func gitAuditDetail(result *drivers.StreamResult, reason string) string {
	payload := map[string]any{}
	if reason != "" {
		payload["reason"] = reason
	}
	if result != nil {
		if result.Repo != "" {
			payload["repo"] = result.Repo
		}
		if result.Service != "" {
			payload["service"] = result.Service
		}
		if len(result.RefsRequested) > 0 {
			payload["refs_requested"] = result.RefsRequested
		}
		if len(result.RefsAdvanced) > 0 {
			payload["refs_advanced"] = result.RefsAdvanced
		}
		if len(result.RefsRejected) > 0 {
			payload["refs_rejected"] = result.RefsRejected
		}
	}
	if len(payload) == 0 {
		return ""
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return string(b)
}

// writeTracker records whether the streaming driver has written
// anything to the response yet, so a mid-stream failure can skip an
// error envelope that would corrupt the already-started stream.
type writeTracker struct {
	http.ResponseWriter
	wrote bool
}

func (t *writeTracker) WriteHeader(code int) {
	t.wrote = true
	t.ResponseWriter.WriteHeader(code)
}

func (t *writeTracker) Write(b []byte) (int, error) {
	t.wrote = true
	return t.ResponseWriter.Write(b)
}

// Flush keeps the http.Flusher contract alive for the driver's
// chunked passthrough.
func (t *writeTracker) Flush() {
	if f, ok := t.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// StartProbeLoop keeps the CP-reachability signal fresh for readiness by
// periodically probing the policy endpoint with a throwaway agent id.
func StartProbeLoop(ctx context.Context, c *policy.Client, agentID string, gap time.Duration) {
	// Probe immediately so a healthy CP can flip readiness fast.
	c.Probe(ctx, agentID)
	go func() {
		t := time.NewTicker(gap)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				c.Probe(ctx, agentID)
			}
		}
	}()
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(b[:])
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, kind, message string) {
	writeJSON(w, code, map[string]string{"error": kind, "message": message})
}

// writeAuthFailure maps an auth.Middleware error to the audit event and
// the response via auth.Classify (S-367): 401 with the fixed auth
// message, or 502 policy_unavailable, never err.Error(). basicChallenge
// adds the git Basic WWW-Authenticate header on 401.
func writeAuthFailure(w http.ResponseWriter, err error, emit func(decision string, code int, detail string), basicChallenge bool) {
	status, code, message := auth.Classify(err)
	detail := message
	if status != http.StatusUnauthorized {
		detail = code
	}
	if status == http.StatusUnauthorized && basicChallenge {
		w.Header().Set("WWW-Authenticate", `Basic realm="skquad-git", charset="UTF-8"`)
	}
	emit(audit.DecisionDeny, status, detail)
	writeError(w, status, code, message)
}
