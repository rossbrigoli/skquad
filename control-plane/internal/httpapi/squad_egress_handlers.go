package httpapi

// ADR-0029 D3 and D6: a squad's egress settings.
//
//	GET /api/v1/squads/{squadID}/egress
//	PUT /api/v1/squads/{squadID}/egress   (If-Match required)
//
// GET: the squad owner or a platform admin; PUT: the squad owner only, like
// the agent exec settings. The body is the whole settings:
// {"hosts": [...], "allow": [...]}. hosts are the names the squad's agents
// may reach through the shared http-proxy; allow are direct CIDR grants,
// which must lie inside a private range unless already stored. Warnings
// (a content host, a stored public grant) do not block the write and come
// back in "warnings". The ETag covers the canonical settings and is sent
// as the header and the body field "etag" (the web OIDC proxy drops other
// response headers).
//
// The settings live in the squad's operating model under "egress" and
// reach the Squad resource with the rest of it. PATCH /squads/{id} keeps
// the stored egress whatever its body says, so a stale board save cannot
// undo a change made here.

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

type squadEgressView struct {
	SquadID  string                `json:"squad_id"`
	Hosts    []string              `json:"hosts"`
	Allow    []domain.EgressGrant  `json:"allow"`
	Warnings []string              `json:"warnings"`
	Presets  []domain.EgressPreset `json:"presets"`
	ETag     string                `json:"etag"`
}

// GET /api/v1/squads/{squadID}/egress
func (s *Server) getSquadEgress(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedOrAdminSquad(w, r)
	if !ok {
		return
	}
	egress, err := domain.SquadEgressFromOperatingModel(squad.OperatingModel)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the squad's stored egress settings cannot be read")
		return
	}
	writeSquadEgressView(w, squad.ID, egress, nil)
}

// PUT /api/v1/squads/{squadID}/egress. Order of checks: auth → If-Match
// present → body → validation → version → write.
func (s *Server) setSquadEgress(w http.ResponseWriter, r *http.Request) {
	squad, ok := s.loadOwnedSquad(w, r)
	if !ok {
		return
	}
	ifMatch := strings.TrimSpace(r.Header.Get("If-Match"))
	if ifMatch == "" || ifMatch == "*" {
		writeError(w, http.StatusPreconditionRequired, "precondition_required",
			"If-Match with the egress settings' etag (from GET /egress) is required; '*' is not accepted")
		return
	}
	var req domain.SquadEgress
	if !decodeJSON(w, r, &req) {
		return
	}
	current, err := domain.SquadEgressFromOperatingModel(squad.OperatingModel)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "the squad's stored egress settings cannot be read")
		return
	}
	next := domain.CanonicalSquadEgress(req)
	errs, warnings := domain.ValidateSquadEgress(next, current)
	if len(errs) > 0 {
		writeError(w, http.StatusBadRequest, "invalid_egress", strings.Join(errs, "; "))
		return
	}
	etag := domain.SquadEgressETag(current)
	if !etagListMatches(ifMatch, etag) {
		writeSquadEgressPreconditionFailed(w)
		return
	}
	if domain.SquadEgressETag(next) == etag {
		// Nothing to change: no write, no audit entry.
		writeSquadEgressView(w, squad.ID, current, warnings)
		return
	}
	added, removed := diffEgressHosts(current.Hosts, next.Hosts)
	metadata, _ := json.Marshal(map[string]any{
		"hosts": next.Hosts, "hosts_added": added, "hosts_removed": removed,
		"allow": next.Allow, "allow_before": current.Allow,
		"warnings": len(warnings),
	})
	ctx := s.pendingUserAuditCtx(r, "squad_egress.set", "squad", squad.ID, squad.ID, metadata)
	if _, err := s.store.SetSquadEgress(ctx, squad.ID, next, etag); err != nil {
		if errors.Is(err, storage.ErrPreconditionFailed) {
			writeSquadEgressPreconditionFailed(w)
			return
		}
		writeStorageError(w, err)
		return
	}
	writeSquadEgressView(w, squad.ID, next, warnings)
}

func writeSquadEgressPreconditionFailed(w http.ResponseWriter) {
	writeError(w, http.StatusPreconditionFailed, "precondition_failed",
		"the squad's egress settings changed since they were read; reload and retry")
}

// diffEgressHosts returns the hosts in next but not current, and the
// reverse, in list order.
func diffEgressHosts(current, next []string) (added, removed []string) {
	added, removed = []string{}, []string{}
	for _, h := range next {
		if !slices.Contains(current, h) {
			added = append(added, h)
		}
	}
	for _, h := range current {
		if !slices.Contains(next, h) {
			removed = append(removed, h)
		}
	}
	return added, removed
}

func writeSquadEgressView(w http.ResponseWriter, squadID string, egress domain.SquadEgress, warnings []string) {
	egress = domain.CanonicalSquadEgress(egress)
	if warnings == nil {
		warnings = domain.SquadEgressWarnings(egress)
	}
	etag := domain.SquadEgressETag(egress)
	w.Header().Set("ETag", `"`+etag+`"`)
	writeJSON(w, http.StatusOK, squadEgressView{
		SquadID:  squadID,
		Hosts:    egress.Hosts,
		Allow:    egress.Allow,
		Warnings: warnings,
		Presets:  domain.EgressPresets,
		ETag:     etag,
	})
}

// validCreateOperatingModel checks a new squad's operating model: a JSON
// object whose egress, if any, passes the same checks as PUT /egress with
// nothing stored (so every direct grant must be private). It writes the
// error response and returns false when refused.
func validCreateOperatingModel(w http.ResponseWriter, raw []byte) bool {
	if !operatingModelIsObject(w, raw) {
		return false
	}
	egress, err := domain.SquadEgressFromOperatingModel(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_egress", "operating_model.egress: "+err.Error())
		return false
	}
	if errs, _ := domain.ValidateSquadEgress(egress, domain.SquadEgress{}); len(errs) > 0 {
		writeError(w, http.StatusBadRequest, "invalid_egress", "operating_model.egress: "+strings.Join(errs, "; "))
		return false
	}
	return true
}

// operatingModelIsObject refuses an operating model that is not a JSON
// object (the stored egress is merged into it by key).
func operatingModelIsObject(w http.ResponseWriter, raw []byte) bool {
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") {
		writeError(w, http.StatusBadRequest, "bad_request", "operating_model must be a JSON object")
		return false
	}
	return true
}
