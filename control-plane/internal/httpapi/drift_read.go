package httpapi

// S-353 (UI-6): artifact drift reports read surface.
//
// The write lane (drift_ingest.go) records one report per
// (resource, host_group) check; owners only ever saw the daily digest
// inbox message. This adds the missing browse path: a platform-admin,
// user-auth GET returning the CURRENT status (latest report per
// resource × host_group) plus a capped recent history, newest first.
//
// Read-only by design — convergence happens by re-applying the approved
// playbook (the ssh apply lane), never from this endpoint.

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// driftReportsHistoryLimit caps the recent-history block so one admin
// poll cannot drag the whole table.
const driftReportsHistoryLimit = 50

// driftReportView is one report decorated with the human-readable
// resource name (the raw UUID is useless in the UI).
type driftReportView struct {
	ID           string    `json:"id"`
	ResourceID   string    `json:"resource_id"`
	ResourceName string    `json:"resource_name"`
	HostGroup    string    `json:"host_group"`
	Playbook     string    `json:"playbook"`
	GitRev       string    `json:"git_rev"`
	CheckedAt    time.Time `json:"checked_at"`
	DriftedHosts []string  `json:"drifted_hosts"`
	InSync       bool      `json:"in_sync"`
}

// handleAdminDriftReports serves GET /api/v1/admin/drift-reports
// (platform_admin only, same gate as the other /admin routes).
func (s *Server) handleAdminDriftReports(w http.ResponseWriter, r *http.Request) {
	if !s.requirePlatformAdmin(w, r) {
		return
	}
	latest, err := s.store.ListLatestDriftReports(r.Context())
	if err != nil {
		writeStorageError(w, err)
		return
	}
	recent, err := s.store.ListRecentDriftReports(r.Context(), driftReportsHistoryLimit)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	names := s.resourceNamesByID(r, latest, recent)
	writeJSON(w, http.StatusOK, map[string]any{
		"latest":        driftReportViews(latest, names, true),
		"recent":        driftReportViews(recent, names, false),
		"history_limit": driftReportsHistoryLimit,
	})
}

// resourceNamesByID resolves the display name for every resource id
// present in the given report sets. A resource that no longer resolves
// (hard-deleted registry row) falls back to its id — the report history
// must stay readable regardless.
func (s *Server) resourceNamesByID(r *http.Request, sets ...[]*domain.DriftReport) map[string]string {
	names := map[string]string{}
	for _, set := range sets {
		for _, rep := range set {
			if _, done := names[rep.ResourceID]; done {
				continue
			}
			name := rep.ResourceID
			if res, err := s.store.GetResourceByID(r.Context(), rep.ResourceID); err == nil && res != nil && res.Name != "" {
				name = res.Name
			}
			names[rep.ResourceID] = name
		}
	}
	return names
}

// driftReportViews projects reports. When sortByStatus is set the rows
// are ordered by resource name then host group (the status board);
// history rows keep their incoming newest-first order.
func driftReportViews(reports []*domain.DriftReport, names map[string]string, sortByStatus bool) []driftReportView {
	out := make([]driftReportView, 0, len(reports))
	for _, rep := range reports {
		hosts := rep.DriftedHosts
		if hosts == nil {
			hosts = []string{}
		}
		out = append(out, driftReportView{
			ID:           rep.ID,
			ResourceID:   rep.ResourceID,
			ResourceName: names[rep.ResourceID],
			HostGroup:    rep.HostGroup,
			Playbook:     rep.Playbook,
			GitRev:       rep.GitRev,
			CheckedAt:    rep.CheckedAt,
			DriftedHosts: hosts,
			InSync:       rep.InSync,
		})
	}
	if sortByStatus {
		slices.SortStableFunc(out, func(a, b driftReportView) int {
			if c := strings.Compare(a.ResourceName, b.ResourceName); c != 0 {
				return c
			}
			return strings.Compare(a.HostGroup, b.HostGroup)
		})
	}
	return out
}
