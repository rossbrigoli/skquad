// S-175: chat turn cancellation ("stop button").
//
// The chat UI's stop button hits POST /agents/{agentID}/chat/cancel. The
// control plane marks the live user chat turn being answered cancelled:
// the oldest pending one, as the runtime answers in order (#612). A
// message_id in the body cancels a queued message instead. The agent
// runtime polls the trigger message status (GET
// /agents/me/messages/{id}) between LLM/tool steps and before posting its
// reply, and abandons the turn when the message is cancelled — so tokens
// stop burning from the next step boundary onward.
//
// Cancellation is best-effort by design: an in-flight LLM call cannot be
// interrupted from outside, and only unanswered user turns are
// cancellable. Answered and dead ones are not.

package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// cancelChatRequest is the optional body of POST .../chat/cancel. Without
// a message_id the turn being answered stops; with one, that message is
// cancelled, such as one queued behind the current turn (#612).
type cancelChatRequest struct {
	MessageID string `json:"message_id"`
}

// cancelAgentChatTurn handles POST /agents/{agentID}/chat/cancel.
// 200 {"cancelled": true, "message_id": "..."} when a live turn was
// stopped, or 200 {"cancelled": false} when there was nothing to cancel
// (agent already replied, no pending turn, or thread was reset).
func (s *Server) cancelAgentChatTurn(w http.ResponseWriter, r *http.Request) {
	target, ok := s.loadAgentForAction(w, r, "talk")
	if !ok {
		return
	}
	var req cancelChatRequest
	if r.ContentLength > 0 && !decodeJSON(w, r, &req) {
		return
	}
	cancelled, err := s.store.CancelChatTurn(
		s.pendingUserAuditCtx(r, "chat.cancel", "message", "", target.SquadID, nil),
		target.ID,
		strings.TrimSpace(req.MessageID),
	)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"cancelled": false})
			return
		}
		writeStorageError(w, err)
		return
	}
	// ADR-0031: the turn's stream ends at once, not at the agent's next
	// step boundary.
	s.notifyChatTurnEvent(r.Context(), target.ID, cancelled.ID, chatStreamEvent{Type: chatEventEnded, Reason: "cancelled"})
	if err := s.syncAgentStatusFromPendingWork(r.Context(), target.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", msgUpdateAgentState)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelled":  true,
		"message_id": cancelled.ID,
	})
}

// getCurrentAgentMessage handles GET /agents/me/messages/{messageID}.
// The runtime uses it to check whether the turn it is processing was
// cancelled by the user (S-175). Scoped to messages addressed to the
// calling agent — anything else is 404, never 403, so the endpoint leaks
// nothing about other agents' traffic.
func (s *Server) getCurrentAgentMessage(w http.ResponseWriter, r *http.Request) {
	principal := currentAgent(r.Context())
	msg, err := s.store.GetMessage(r.Context(), chi.URLParam(r, "messageID"))
	if err != nil || msg.ToAgentID != principal.Agent.ID {
		writeError(w, http.StatusNotFound, "not_found", "message not found")
		return
	}
	writeJSON(w, http.StatusOK, msg)
}
