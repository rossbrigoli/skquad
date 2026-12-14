// S-395 — agent-facing chat history of a squad-mate.
//
// GET /api/v1/agents/me/peers/{agentID}/chat?limit=<n>
//
// The sessions_history built-in reads another agent's chat with this
// route. It used to call the human route GET /agents/{id}/chat, which
// sits behind human auth and always answered 401 to an agent credential.
// Human auth is unchanged; this is a separate agent route with its own,
// narrower rule:
//
//   - the platform sessions_history flag must be on (403 tool_disabled),
//   - the caller must hold the sessions_history built-in grant
//     (S-390/ADR-0023; 403 tool_not_granted, like web_search),
//   - the target must be in the caller's own squad. An unknown agent and
//     an agent of another squad get the same 404, so the route cannot be
//     used to probe other squads. Cross-squad access grants do not widen
//     it.
//
// The body is the squad owner's view of the human route (same message
// objects, held task-thread messages left out, sender names resolved),
// bounded to the newest `limit` messages (default 50, max 200) in
// oldest-first order.
package httpapi

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

const (
	peerChatDefaultLimit = 50
	peerChatMaxLimit     = 200
	msgPeerNotInSquad    = "agent not found in your squad"
)

// peerChatHistoryView is the response of GET /agents/me/peers/{id}/chat.
// Total counts the visible messages before the limit was applied, so
// the runtime can say how many older entries it did not get.
type peerChatHistoryView struct {
	AgentID  string            `json:"agent_id"`
	Messages []*domain.Message `json:"messages"`
	Total    int               `json:"total"`
	Limit    int               `json:"limit"`
}

func (s *Server) listPeerChatHistory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal := currentAgent(ctx)

	cfg, err := s.store.GetBuiltinTool(ctx, domain.BuiltinToolSessionsHistory)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		writeStorageError(w, err)
		return
	}
	if err != nil || cfg == nil || !cfg.Enabled {
		writeError(w, http.StatusForbidden, "tool_disabled", "sessions_history is disabled by platform policy")
		return
	}
	held, err := s.store.AgentHoldsBuiltinGrant(ctx, principal.Agent.ID, domain.BuiltinToolSessionsHistory)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if !held {
		writeError(w, http.StatusForbidden, "tool_not_granted", "sessions_history is not granted to this agent")
		return
	}

	targetID := chi.URLParam(r, "agentID")
	if !isUUID(targetID) {
		writeError(w, http.StatusNotFound, "not_found", msgPeerNotInSquad)
		return
	}
	target, err := s.store.GetAgent(ctx, targetID)
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", msgPeerNotInSquad)
		return
	}
	if err != nil {
		writeStorageError(w, err)
		return
	}
	if target.SquadID != principal.Agent.SquadID {
		writeError(w, http.StatusNotFound, "not_found", msgPeerNotInSquad)
		return
	}

	messages, err := s.store.ListAgentMessageHistory(ctx, target.ID)
	if err != nil {
		writeStorageError(w, err)
		return
	}
	// T-15: held task-thread messages are not part of the chat yet (same
	// rule as the human route).
	messages = filterHeldMessages(messages)
	total := len(messages)
	limit := boundedIntQuery(r, "limit", peerChatDefaultLimit, peerChatMaxLimit)
	if total > limit {
		messages = messages[total-limit:]
	}
	refs := make([]actorRef, 0, len(messages))
	for _, msg := range messages {
		refs = append(refs, actorRef{kind: msg.FromType, id: msg.FromID})
	}
	decorateMessages(messages, s.resolveActorDisplays(ctx, refs))
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusOK, peerChatHistoryView{
		AgentID:  target.ID,
		Messages: messages,
		Total:    total,
		Limit:    limit,
	})
}
