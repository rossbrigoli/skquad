package httpapi

// S-390 phase 2 (ADR-0023): the agent endpoints that back exactly one
// built-in tool refuse a call when the tool is off for the agent, with
// the same rule GET /agents/me/tools reports (enabled = platform flag &&
// the agent's grant):
//
//   - 403 tool_disabled when the platform flag is off (checked first, so a
//     platform-disabled tool answers the same for every agent);
//   - 403 tool_not_granted when the agent does not hold the grant.
//
// Endpoints the runtime's own loop also calls (task claim/start/complete/
// block, reads, ack/fail, heartbeat and the other plumbing) are not gated.
// POST /messages carries both chat replies and send_message, so it has its
// own check (requireSendMessageGrant).

import (
	"errors"
	"net/http"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// requireBuiltinTool is route middleware: the handler runs only when the
// calling agent may use tool.
func (s *Server) requireBuiltinTool(tool string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.builtinToolAllowed(w, r, tool) {
				next.ServeHTTP(w, r)
			}
		})
	}
}

// builtinToolAllowed answers 403 and returns false unless the platform
// flag of tool is on and the calling agent holds its grant.
func (s *Server) builtinToolAllowed(w http.ResponseWriter, r *http.Request, tool string) bool {
	ctx := r.Context()
	cfg, err := s.store.GetBuiltinTool(ctx, tool)
	if err != nil && !errors.Is(err, storage.ErrNotFound) {
		writeStorageError(w, err)
		return false
	}
	if err != nil || cfg == nil || !cfg.Enabled {
		writeError(w, http.StatusForbidden, "tool_disabled", tool+" is disabled by platform policy")
		return false
	}
	held, err := s.store.AgentHoldsBuiltinGrant(ctx, currentAgent(ctx).Agent.ID, tool)
	if err != nil {
		writeStorageError(w, err)
		return false
	}
	if !held {
		writeError(w, http.StatusForbidden, "tool_not_granted", tool+" is not granted to this agent")
		return false
	}
	return true
}

// requireSendMessageGrant gates POST /agents/me/messages (option A,
// agreed with the reviewer). No grant is needed for:
//
//   - a message to the agent itself (the runtime's chat replies and
//     transcript copies);
//   - a reply to a peer that names, as correlation_id, a consult this
//     agent received from that same peer (the runtime answering a
//     consult). The body is untrusted, so the consult is looked up here.
//
// Anything else is a new send and needs send_message.
func (s *Server) requireSendMessageGrant(w http.ResponseWriter, r *http.Request, targetID string, messageType domain.MessageType, correlationID string) bool {
	me := currentAgent(r.Context()).Agent.ID
	if targetID == me {
		return true
	}
	if messageType == domain.MessageReply && isUUID(targetID) && isUUID(correlationID) {
		received, err := s.store.AgentReceivedConsult(r.Context(), me, targetID, correlationID)
		if err != nil {
			writeStorageError(w, err)
			return false
		}
		if received {
			return true
		}
	}
	return s.builtinToolAllowed(w, r, domain.BuiltinToolSendMessage)
}
