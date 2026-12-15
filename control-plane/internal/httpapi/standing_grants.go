package httpapi

// S-331: direct standing-grant creation. Before this, a standing grant
// could only be born from a live confirmation ("Approve This and
// Future"). Owners can now pre-authorize (resource, agent, tool) up
// front from the UI — POST /api/v1/standing-grants. The row is written
// through the same UpsertStandingGrant path as the confirmation flow,
// so the live-uniqueness invariant holds (at most one live row per
// resource+agent+tool; re-creating refreshes the expiry of the live
// row instead of stacking a second one).
//
// Authority mirrors the confirmation gates: the resource's owner
// attribute or a platform_admin may create. The gateway checks
// standing grants FIRST on gated calls, so a created row takes effect
// within the gateway cache TTL (≤30s), same as revoke.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

var (
	errStandingGrantNotFound  = errors.New("standing grant: resource or agent not found")
	errStandingGrantForbidden = errors.New("standing grant: caller lacks authority")
	errStandingGrantInvalid   = errors.New("standing grant: invalid request")
)

// createStandingGrantRequest is the POST body. ExpiresAt is optional;
// omitted ⇒ standingGrantDefaultExpiry (+90d), matching the
// confirmation approve-standing default so both creation paths agree.
type createStandingGrantRequest struct {
	ResourceID string     `json:"resource_id"`
	AgentID    string     `json:"agent_id"`
	Tool       string     `json:"tool"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

func (s *Server) createStandingGrant(ctx context.Context, caller *domain.User, req createStandingGrantRequest) (*domain.StandingGrant, error) {
	if strings.TrimSpace(req.ResourceID) == "" || strings.TrimSpace(req.AgentID) == "" || strings.TrimSpace(req.Tool) == "" {
		return nil, fmt.Errorf("%w: resource_id, agent_id and tool are required", errStandingGrantInvalid)
	}
	resource, err := s.store.GetResourceByID(ctx, req.ResourceID)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, errStandingGrantNotFound
		}
		return nil, err
	}
	if _, err := s.store.GetAgent(ctx, req.AgentID); err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return nil, errStandingGrantNotFound
		}
		return nil, err
	}
	// Same authority as the confirmation decisions (owner attribute or
	// platform_admin) — a standing grant is exactly a pre-authorized
	// confirmation, so it must not be cheaper to obtain.
	if err := requireConfirmationAuthority(caller, resource); err != nil {
		return nil, errStandingGrantForbidden
	}
	now := time.Now().UTC()
	expiresAt := now.Add(standingGrantDefaultExpiry)
	if req.ExpiresAt != nil {
		if !req.ExpiresAt.After(now) {
			return nil, fmt.Errorf("%w: expires_at must be in the future", errStandingGrantInvalid)
		}
		expiresAt = req.ExpiresAt.UTC()
	}
	tool := strings.TrimSpace(req.Tool)
	// S-456: the audit entry commits with the grant; the store adds
	// standing_grant_id, which is only known once the row is upserted.
	auditCtx := withConfirmationAudit(ctx, "user", caller.ID, "standing_grant.create", resource.ID, map[string]any{
		"agent_id":   req.AgentID,
		"tool":       tool,
		"expires_at": expiresAt.Format(time.RFC3339),
		"source":     "api",
	})
	grant, err := s.store.UpsertStandingGrant(auditCtx, &domain.StandingGrant{
		ResourceID: resource.ID,
		AgentID:    req.AgentID,
		Tool:       tool,
		ExpiresAt:  expiresAt,
		CreatedBy:  caller.ID,
	})
	if err != nil {
		return nil, err
	}
	return grant, nil
}

// createStandingGrantHandler handles POST /api/v1/standing-grants.
// 201 on create; re-creating a live (resource, agent, tool) upserts the
// existing row (refreshed expiry) and also answers 201 with the live row.
func (s *Server) createStandingGrantHandler(w http.ResponseWriter, r *http.Request) {
	var req createStandingGrantRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	grant, err := s.createStandingGrant(r.Context(), currentUser(r.Context()), req)
	if err != nil {
		writeStandingGrantError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, grant)
}

func writeStandingGrantError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errStandingGrantNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, errStandingGrantForbidden):
		writeError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, errStandingGrantInvalid):
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal", "standing grant creation failed")
	}
}
