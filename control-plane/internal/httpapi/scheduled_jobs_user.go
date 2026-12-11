package httpapi

// S-348 (UI-1): user-facing scheduled-jobs management.
//
// The S-281 surface under /agents/me/scheduled-jobs is agent-token only
// and implicitly scoped to the calling agent, so a human could never
// see or manage the cron jobs their agents scheduled. These routes add
// the owner-facing view for the agent detail screen, reusing the exact
// authz rule the S-174 inbox screen established (squad owner or
// platform_admin via loadAgentOwnerOrAdmin — no grant-based access).
//
// Auth model:
//   - GET    /agents/{id}/scheduled-jobs                  squad owner or platform_admin
//   - POST   /agents/{id}/scheduled-jobs/{jid}/pause      squad owner or platform_admin
//   - POST   /agents/{id}/scheduled-jobs/{jid}/resume     squad owner or platform_admin
//   - DELETE /agents/{id}/scheduled-jobs/{jid}            squad owner or platform_admin
//
// A job whose agent_id does not match {agentID} is a 404 (not 403):
// cross-agent job IDs must not be distinguishable from nonexistent ones
// through this surface. The agent-token routes are untouched — an
// agent still only ever sees its own jobs.

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const (
	auditScheduledJobPaused  = "scheduled_job.pause"
	auditScheduledJobResumed = "scheduled_job.resume"
	auditScheduledJobDeleted = "scheduled_job.delete"
)

// loadScheduledJobForAgent resolves {jobID} under the {agentID} and
// enforces ownership: the job must belong to that agent. Caller must
// already have passed loadAgentOwnerOrAdmin for {agentID}.
func (s *Server) loadScheduledJobForAgent(w http.ResponseWriter, r *http.Request, agentID string) (*domain.ScheduledJob, bool) {
	job, err := s.store.GetScheduledJob(r.Context(), chi.URLParam(r, "jobID"))
	if err != nil {
		writeStorageError(w, err)
		return nil, false
	}
	if job.AgentID != agentID {
		writeError(w, http.StatusNotFound, "not_found", "scheduled job not found for this agent")
		return nil, false
	}
	return job, true
}

// listAgentScheduledJobs serves the owner-facing scheduled-jobs panel:
// every job the agent has, enabled or not (disabled reason included).
func (s *Server) listAgentScheduledJobs(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	jobs, err := s.store.ListScheduledJobs(r.Context(), agent.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

// pauseAgentScheduledJob disables a job without recomputing anything:
// same store call the agent-facing pause uses.
func (s *Server) pauseAgentScheduledJob(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	job, ok := s.loadScheduledJobForAgent(w, r, agent.ID)
	if !ok {
		return
	}
	if err := s.recordUserAuditRequired(r, auditScheduledJobPaused, "scheduled_job", job.ID, job.SquadID, nil); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to audit scheduled job pause")
		return
	}
	updated, err := s.store.SetScheduledJobEnabled(r.Context(), job.ID, false, time.Time{})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// resumeAgentScheduledJob re-enables a job. Mirrors the agent-facing
// resume semantics exactly: the cap still applies, and next_run_at is
// recomputed from NOW so a paused job never replays the interval it
// spent paused.
func (s *Server) resumeAgentScheduledJob(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	job, ok := s.loadScheduledJobForAgent(w, r, agent.ID)
	if !ok {
		return
	}
	if err := s.enforceCronJobCap(r, agent.ID); err != nil {
		writeError(w, http.StatusConflict, "too_many_active_jobs", err.Error())
		return
	}
	nextRun, err := domain.ComputeNextRun(job.ScheduleKind, job.ScheduleSpec, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_schedule", err.Error())
		return
	}
	if err := s.recordUserAuditRequired(r, auditScheduledJobResumed, "scheduled_job", job.ID, job.SquadID, nil); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to audit scheduled job resume")
		return
	}
	updated, err := s.store.SetScheduledJobEnabled(r.Context(), job.ID, true, nextRun)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// deleteAgentScheduledJob removes a job outright. Required-audit
// before delete, same posture as the inbox delete (S-198): if the
// audit cannot be written, the delete fails too.
func (s *Server) deleteAgentScheduledJob(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	job, ok := s.loadScheduledJobForAgent(w, r, agent.ID)
	if !ok {
		return
	}
	metadata, _ := json.Marshal(map[string]any{
		"agent_id":      job.AgentID,
		"schedule_kind": string(job.ScheduleKind),
		"enabled":       job.Enabled,
	})
	if err := s.recordUserAuditRequired(r, auditScheduledJobDeleted, "scheduled_job", job.ID, job.SquadID, metadata); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "failed to audit scheduled job delete")
		return
	}
	if err := s.store.DeleteScheduledJob(r.Context(), job.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
