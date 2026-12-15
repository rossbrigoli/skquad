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
// S-442 adds create and edit, so the owner can set up a routine
// without asking the agent to. Create follows the agent-facing create
// exactly (cron kill switch, maxActiveJobs cap, same schedule
// validation); the fired task is created by the user. Edit changes the
// title, message or schedule and never pauses or resumes: that stays
// with the pause/resume routes.
//
// Auth model:
//   - GET    /agents/{id}/scheduled-jobs                  squad owner or platform_admin
//   - POST   /agents/{id}/scheduled-jobs                  squad owner or platform_admin
//   - PATCH  /agents/{id}/scheduled-jobs/{jid}            squad owner or platform_admin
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
	auditScheduledJobPaused  = "scheduled_job.pause"
	auditScheduledJobResumed = "scheduled_job.resume"
	auditScheduledJobDeleted = "scheduled_job.delete"
	auditScheduledJobCreated = "scheduled_job.create"
	auditScheduledJobUpdated = "scheduled_job.update"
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
	// S-460: the Routines tab says so when the platform switch is off
	// (nothing runs, whatever each routine's own state).
	on, err := cronSchedulingOn(r.Context(), s.store)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs, "scheduling_enabled": on})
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
	// S-442: the audit commits with the change (the store drains it, S-446).
	ctx := s.pendingUserAuditCtx(r, auditScheduledJobPaused, "scheduled_job", job.ID, job.SquadID, nil)
	updated, err := s.store.SetScheduledJobEnabled(ctx, job.ID, false, time.Time{})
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
	if !s.cronToolEnabled(w, r) {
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
	ctx := s.pendingUserAuditCtx(r, auditScheduledJobResumed, "scheduled_job", job.ID, job.SquadID, nil)
	updated, err := s.store.SetScheduledJobEnabled(ctx, job.ID, true, nextRun)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// deleteAgentScheduledJob removes a job outright. The audit commits in
// the same transaction as the delete (S-442 on the S-446 store drain):
// if it cannot be written, the delete fails too, and a failed delete
// leaves no audit.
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
	ctx := s.pendingUserAuditCtx(r, auditScheduledJobDeleted, "scheduled_job", job.ID, job.SquadID, metadata)
	if err := s.store.DeleteScheduledJob(ctx, job.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// validScheduledMessage trims and checks a routine's message; ok is
// false after the 400 has been written.
func validScheduledMessage(w http.ResponseWriter, raw string) (string, bool) {
	message := strings.TrimSpace(raw)
	if message == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "message is required")
		return "", false
	}
	if len(message) > domain.MaxScheduledMessageChars {
		writeError(w, http.StatusBadRequest, "bad_request",
			fmt.Sprintf("message exceeds %d characters", domain.MaxScheduledMessageChars))
		return "", false
	}
	return message, true
}

// validSchedule builds the spec and the first fire time from now; ok is
// false after the 400 has been written. A one-shot time in the past
// fails here.
func validSchedule(w http.ResponseWriter, req scheduledJobScheduleRequest) (domain.ScheduleKind, json.RawMessage, time.Time, bool) {
	kind := domain.ScheduleKind(strings.TrimSpace(req.Kind))
	spec, err := domain.BuildScheduleSpec(kind, req.At, req.IntervalSeconds, req.Expression, req.Timezone)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_schedule", err.Error())
		return "", nil, time.Time{}, false
	}
	nextRun, err := domain.ComputeNextRun(kind, spec, time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_schedule", err.Error())
		return "", nil, time.Time{}, false
	}
	return kind, spec, nextRun, true
}

// createAgentScheduledJob is the S-442 owner-side create: the same
// checks as the agent-facing create, with the user as creator.
func (s *Server) createAgentScheduledJob(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	var req createScheduledJobRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	message, ok := validScheduledMessage(w, req.Message)
	if !ok {
		return
	}
	if !s.cronToolEnabled(w, r) {
		return
	}
	kind, spec, nextRun, ok := validSchedule(w, req.Schedule)
	if !ok {
		return
	}
	if err := s.enforceCronJobCap(r, agent.ID); err != nil {
		writeError(w, http.StatusConflict, "too_many_active_jobs", err.Error())
		return
	}
	user := currentUser(r.Context())
	if user == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "a signed-in user is required")
		return
	}
	id := uuid.NewString()
	metadata, _ := json.Marshal(map[string]any{
		"agent_id":      agent.ID,
		"schedule_kind": string(kind),
	})
	ctx := s.pendingUserAuditCtx(r, auditScheduledJobCreated, "scheduled_job", id, agent.SquadID, metadata)
	created, err := s.store.CreateScheduledJob(ctx, &domain.ScheduledJob{
		ID:            id,
		AgentID:       agent.ID,
		SquadID:       agent.SquadID,
		Title:         trimRunes(strings.TrimSpace(req.Title), maxScheduledJobTitle),
		Message:       message,
		ScheduleKind:  kind,
		ScheduleSpec:  spec,
		Enabled:       true,
		NextRunAt:     nextRun,
		CreatedByType: "user",
		CreatedByID:   user.ID,
	})
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

// updateScheduledJobRequest is the S-442 edit body. An absent field
// keeps its value; there is deliberately no enabled field (unknown
// fields are rejected), so an edit can never pause or resume a job.
type updateScheduledJobRequest struct {
	Title    *string                      `json:"title,omitempty"`
	Message  *string                      `json:"message,omitempty"`
	Schedule *scheduledJobScheduleRequest `json:"schedule,omitempty"`
}

// updateAgentScheduledJob edits a routine. Only real changes are
// written. A new schedule moves next_run_at only while the job is
// enabled (resume recomputes it anyway); a message-only edit keeps the
// next fire time. A new message or schedule clears the failure count.
func (s *Server) updateAgentScheduledJob(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	job, ok := s.loadScheduledJobForAgent(w, r, agent.ID)
	if !ok {
		return
	}
	var req updateScheduledJobRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	upd, changed, ok := buildScheduledJobUpdate(w, job, req)
	if !ok {
		return
	}
	if len(changed) == 0 {
		writeJSON(w, http.StatusOK, job)
		return
	}
	metadata, _ := json.Marshal(map[string]any{
		"agent_id": job.AgentID,
		"changed":  changed,
	})
	ctx := s.pendingUserAuditCtx(r, auditScheduledJobUpdated, "scheduled_job", job.ID, job.SquadID, metadata)
	updated, err := s.store.UpdateScheduledJob(ctx, job.ID, upd)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

// buildScheduledJobUpdate validates the edit against the stored job and
// keeps only the fields that differ; changed names them for the audit.
func buildScheduledJobUpdate(w http.ResponseWriter, job *domain.ScheduledJob, req updateScheduledJobRequest) (storage.ScheduledJobUpdate, []string, bool) {
	var upd storage.ScheduledJobUpdate
	changed := []string{}
	if req.Title != nil {
		title := trimRunes(strings.TrimSpace(*req.Title), maxScheduledJobTitle)
		if title != job.Title {
			upd.Title = &title
			changed = append(changed, "title")
		}
	}
	if req.Message != nil {
		message, ok := validScheduledMessage(w, *req.Message)
		if !ok {
			return upd, nil, false
		}
		if message != job.Message {
			upd.Message = &message
			changed = append(changed, "message")
		}
	}
	if req.Schedule != nil {
		scheduleChanged, ok := applyScheduleEdit(w, job, *req.Schedule, &upd)
		if !ok {
			return upd, nil, false
		}
		if scheduleChanged {
			changed = append(changed, "schedule")
		}
	}
	return upd, changed, true
}

// applyScheduleEdit validates a schedule edit and, when it differs from
// the stored schedule, sets it on upd; the next fire time moves only
// while the job is enabled. ok is false once a 400 has been written.
func applyScheduleEdit(w http.ResponseWriter, job *domain.ScheduledJob, req scheduledJobScheduleRequest, upd *storage.ScheduledJobUpdate) (changed, ok bool) {
	kind, spec, nextRun, ok := validSchedule(w, req)
	if !ok {
		return false, false
	}
	if kind == job.ScheduleKind && jsonEqual(spec, job.ScheduleSpec) {
		return false, true
	}
	upd.ScheduleKind = &kind
	upd.ScheduleSpec = spec
	if job.Enabled {
		upd.NextRunAt = nextRun
	}
	return true, true
}

// jsonEqual compares two JSON documents by value, so key order and
// spacing from Postgres jsonb do not count as a change.
func jsonEqual(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return false
	}
	ja, _ := json.Marshal(va)
	jb, _ := json.Marshal(vb)
	return string(ja) == string(jb)
}
