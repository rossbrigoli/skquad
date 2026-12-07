// Package httpapi exposes the gitops-service HTTP API consumed by
// agents through the tool-gateway `rest` driver:
//
//	POST /promote          {component, tag} → PR (auto-merged when allowed)
//	GET  /status/{pr}      PR state for a promotion
//	GET  /healthz          liveness
//
// Authentication: `Authorization: Bearer <token>` — the per-agent
// credential the gateway injects for the registered gitops-service rest
// resource. The token hashes to exactly one active principal.
//
// Deny mapping: format problems -> 400, policy denials -> 403, rate
// limit -> 429, upstream (GitHub) failures -> 502 (fail-closed). Error
// bodies are {"error":"<code>","reason":"<safe text>"}.
package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/rossbrigoli/skquad/gitops-service/internal/audit"
	"github.com/rossbrigoli/skquad/gitops-service/internal/authn"
	"github.com/rossbrigoli/skquad/gitops-service/internal/promote"
)

// Deps wires the server.
type Deps struct {
	Store *authn.Store
	Val   *promote.Validator
	Orch  *promote.Orchestrator
	Audit audit.Emitter
}

// Server is the HTTP handler set.
type Server struct {
	deps Deps
}

// NewServer builds the server.
func NewServer(deps Deps) *Server {
	if deps.Audit == nil {
		deps.Audit = audit.Nop{}
	}
	return &Server{deps: deps}
}

// Handler returns the routed http.Handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("POST /promote", s.auth(s.handlePromote))
	mux.HandleFunc("GET /status/{pr}", s.auth(s.handleStatus))
	return mux
}

type errorBody struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handlePromote(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	body, err := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if err != nil {
		s.denied(w, p, "", "invalid_request", "unreadable body")
		return
	}
	var req promote.Request
	if err := json.Unmarshal(body, &req); err != nil {
		s.denied(w, p, "", "invalid_request", "invalid JSON body")
		return
	}

	dec := s.deps.Val.Validate(p, req)
	if !dec.Allowed {
		s.denied(w, p, req.Component, dec.Code, dec.Reason)
		return
	}

	res, runErr := s.deps.Orch.Run(r.Context(), p, req)
	if runErr != nil {
		code, reason := classify(runErr.Error())
		principal := p.ID
		s.deps.Audit.Emit("promotion", map[string]any{
			"decision":  "error",
			"principal": principal,
			"component": req.Component,
			"tag":       req.Tag,
			"code":      code,
		})
		writeErr(w, statusForCode(code), code, reason)
		return
	}
	s.deps.Audit.Emit("promotion", map[string]any{
		"decision":   "allow",
		"principal":  p.ID,
		"promotion":  res.PromotionID,
		"component":  res.Component,
		"tag":        res.Tag,
		"pr_number":  res.PRNumber,
		"state":      res.State,
		"auto_merge": res.State == "merged",
	})
	writeJSON(w, http.StatusCreated, res)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	num, err := strconv.Atoi(r.PathValue("pr"))
	if err != nil || num <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid_pr", "pr must be a positive integer")
		return
	}
	pr, err := s.deps.Orch.GetPR(r.Context(), num)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "github_unavailable", "")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pr_number":   pr.Number,
		"url":         pr.HTMLURL,
		"state":       pr.State,
		"merged":      pr.Merged,
		"mergeable":   pr.Mergeable,
		"merge_state": pr.MergeState,
	})
}

// classify maps orchestrator errors ("<code>: detail") to code+reason.
func classify(msg string) (string, string) {
	if i := strings.Index(msg, ":"); i > 0 && promote.IsCode(msg[:i]) {
		return msg[:i], msg[i+1:]
	}
	return promote.CodeUpstreamFailed, "promotion failed"
}

func (s *Server) denied(w http.ResponseWriter, p *authn.Principal, component, code, reason string) {
	principal := "<anonymous>"
	if p != nil {
		principal = p.ID
	}
	s.deps.Audit.Emit("promotion", map[string]any{
		"decision":  "deny",
		"principal": principal,
		"component": component,
		"code":      code,
	})
	writeErr(w, statusForCode(code), code, reason)
}

// statusForCode maps governance codes to HTTP statuses.
func statusForCode(code string) int {
	switch code {
	case promote.CodeInvalidTag, promote.CodeDigestUnsupported, promote.CodeNoChange, "invalid_request":
		return http.StatusBadRequest
	case promote.CodeRateLimited:
		return http.StatusTooManyRequests
	case promote.CodeFileNotFound, promote.CodeEditFailed, promote.CodeUpstreamFailed:
		return http.StatusBadGateway
	default: // unknown_component, component_not_allowed, everything else
		return http.StatusForbidden
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, reason string) {
	writeJSON(w, status, errorBody{Error: code, Reason: reason})
}

// context plumbing

type principalKey struct{}

func withPrincipal(ctx context.Context, p *authn.Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

func principalFrom(ctx context.Context) *authn.Principal {
	p, _ := ctx.Value(principalKey{}).(*authn.Principal)
	return p
}

// auth is the bearer-token authentication middleware.
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r.Header.Get("Authorization"))
		p := s.deps.Store.Authenticate(token)
		if p == nil {
			s.deps.Audit.Emit("gitops_unauthenticated", map[string]any{"path": r.URL.Path})
			writeErr(w, http.StatusUnauthorized, "unauthenticated", "")
			return
		}
		next(w, r.WithContext(withPrincipal(r.Context(), p)))
	}
}

func bearerToken(authorization string) string {
	const prefix = "Bearer "
	if len(authorization) <= len(prefix) || !strings.EqualFold(authorization[:len(prefix)], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(authorization[len(prefix):])
}
