// S-447: delete one agent memory from the agent page's Memory tab.
//
// DELETE /api/v1/agents/{agentID}/memory/{memoryID}
//
// Squad owner or platform admin (the same rule as the memory list). The
// user makes the agent forget something, so the audit says exactly what
// was forgotten: memory.delete carries the entry's full content, its
// provenance and trust level, the task it came from and when it was
// saved, with the user as actor. The audit commits in the same
// transaction as the delete; an unknown id, or one that belongs to
// another agent, is 404 with no audit.
//
// The delete is hard, so the audit row is the only copy left. The audit
// log is append-only and unbounded, so the text in it is capped at
// memoryDeleteAuditContentCap bytes (cut on a character boundary), with
// content_truncated and the full content_bytes when it was cut.

package httpapi

import (
	"encoding/json"
	"net/http"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

const (
	auditMemoryDelete           = "memory.delete"
	memoryDeleteAuditContentCap = 8 * 1024
)

// capAuditContent cuts s to at most limit bytes without splitting a
// character, and reports whether it cut anything.
func capAuditContent(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

func (s *Server) deleteAgentMemory(w http.ResponseWriter, r *http.Request) {
	agent, ok := s.loadAgentOwnerOrAdmin(w, r)
	if !ok {
		return
	}
	memory, err := s.store.GetAgentMemory(r.Context(), agent.ID, chi.URLParam(r, "memoryID"))
	if err != nil {
		writeStorageError(w, err)
		return
	}
	ctx := s.pendingUserAuditCtx(r, auditMemoryDelete, "agent", agent.ID, agent.SquadID, memoryDeleteAuditMetadata(memory, nil))
	if err := s.store.DeleteAgentMemory(ctx, agent.ID, memory.ID); err != nil {
		writeStorageError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// memoryDeleteAuditMetadata is the memory.delete audit metadata for one
// removed memory (S-447), plus any extra fields (S-461: plan_id, op_id,
// merged_into). The text is capped; see memoryDeleteAuditContentCap.
func memoryDeleteAuditMetadata(memory *domain.AgentMemory, extra map[string]any) json.RawMessage {
	content, truncated := capAuditContent(memory.Content, memoryDeleteAuditContentCap)
	fields := map[string]any{
		"memory_id":      memory.ID,
		"content":        content,
		"provenance":     memory.Provenance,
		"trust_level":    memory.TrustLevel,
		"source_task_id": memory.SourceTaskID,
		"saved_at":       memory.CreatedAt.UTC().Format(time.RFC3339),
	}
	if truncated {
		fields["content_truncated"] = true
		fields["content_bytes"] = len(memory.Content)
	}
	for k, v := range extra {
		fields[k] = v
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		// Only plain strings, numbers and booleans go in: unreachable.
		return json.RawMessage(`{}`)
	}
	return raw
}
