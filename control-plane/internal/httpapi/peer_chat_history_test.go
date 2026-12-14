package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

// S-395: GET /agents/me/peers/{agentID}/chat — the agent route the
// sessions_history built-in uses to read a squad-mate's chat.

func peerChatPath(agentID string) string {
	return "/api/v1/agents/me/peers/" + agentID + "/chat"
}

// postUserChat sends a chat message to agentID as the dev-auth user.
func postUserChat(t *testing.T, handler http.Handler, agentID, text string) domain.Message {
	t.Helper()
	var sent domain.Message
	doJSON(t, handler, http.MethodPost, pathAgentsPrefix+agentID+"/chat", map[string]any{"message": text}, http.StatusCreated, &sent)
	return sent
}

func TestS395PeerChatSameSquadReturnsHistory(t *testing.T) {
	f := newDelegationFixture(t)
	sent := postUserChat(t, f.handler, f.workerID, "hello worker")

	var got peerChatHistoryView
	rec := doAgentRequest(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath(f.workerID), nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, f.workerID, got.AgentID)
	require.Equal(t, 1, got.Total)
	require.Equal(t, peerChatDefaultLimit, got.Limit)
	require.Len(t, got.Messages, 1)
	require.Equal(t, sent.ID, got.Messages[0].ID)
	require.NotEmpty(t, got.Messages[0].FromDisplay, "sender names are resolved like the human route")
	require.JSONEq(t, `{"message":"hello worker"}`, string(got.Messages[0].Payload))
}

func TestS395PeerChatLimitKeepsNewestAndIsCapped(t *testing.T) {
	f := newDelegationFixture(t)
	for i := 0; i < 3; i++ {
		postUserChat(t, f.handler, f.workerID, fmt.Sprintf("msg %d", i))
	}

	var got peerChatHistoryView
	doAgentJSON(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath(f.workerID)+"?limit=2", nil, http.StatusOK, &got)
	require.Equal(t, 3, got.Total)
	require.Equal(t, 2, got.Limit)
	require.Len(t, got.Messages, 2)
	require.JSONEq(t, `{"message":"msg 1"}`, string(got.Messages[0].Payload), "the newest messages, oldest first")
	require.JSONEq(t, `{"message":"msg 2"}`, string(got.Messages[1].Payload))

	doAgentJSON(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath(f.workerID)+"?limit=100000", nil, http.StatusOK, &got)
	require.Equal(t, peerChatMaxLimit, got.Limit, "limit is capped")
	require.Len(t, got.Messages, 3)
}

func TestS395PeerChatOtherSquadIs404(t *testing.T) {
	f := newDelegationFixture(t)
	var other domain.Squad
	doJSON(t, f.handler, http.MethodPost, "/api/v1/squads", map[string]any{"name": "Other Squad"}, http.StatusCreated, &other)
	var outsider domain.Agent
	doJSON(t, f.handler, http.MethodPost, pathSquadsPrefix+other.ID+pathAgents, map[string]any{"name": "Outsider"}, http.StatusCreated, &outsider)
	postUserChat(t, f.handler, outsider.ID, "private to the other squad")

	rec := doAgentRequest(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath(outsider.ID), nil)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Equal(t, "not_found", errorCode(t, rec))
	require.NotContains(t, rec.Body.String(), "private to the other squad")

	// An unknown id and a malformed id answer the same way: no probe.
	for _, id := range []string{"00000000-0000-4000-8000-000000000000", "not-a-uuid"} {
		rec = doAgentRequest(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath(id), nil)
		require.Equal(t, http.StatusNotFound, rec.Code, id)
		require.Equal(t, "not_found", errorCode(t, rec), id)
	}
}

func TestS395PeerChatNotGrantedIs403(t *testing.T) {
	f := newDelegationFixture(t)
	postUserChat(t, f.handler, f.workerID, "hello worker")
	revokeBuiltins(t, f.handler, f.senderID, domain.BuiltinToolSessionsHistory)

	rec := doAgentRequest(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath(f.workerID), nil)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Equal(t, "tool_not_granted", errorCode(t, rec))
	require.NotContains(t, rec.Body.String(), "hello worker")

	// The grant check comes before the target lookup: an ungranted
	// caller learns nothing about other ids either.
	rec = doAgentRequest(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath("00000000-0000-4000-8000-000000000000"), nil)
	require.Equal(t, http.StatusForbidden, rec.Code)
	require.Equal(t, "tool_not_granted", errorCode(t, rec))

	grantBuiltins(t, f.handler, f.senderID, domain.BuiltinToolSessionsHistory)
	doAgentJSONNoBody(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath(f.workerID), nil, http.StatusOK)
}

func TestS395PeerChatPlatformDisabledIs403(t *testing.T) {
	f := newDelegationFixture(t)
	doJSON(t, f.handler, http.MethodPatch, pathAdminTools+"/sessions_history", map[string]any{"enabled": false}, http.StatusOK, &builtinToolAdminView{})

	rec := doAgentRequest(t, f.handler, f.senderID, f.senderCred, http.MethodGet, peerChatPath(f.workerID), nil)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Equal(t, "tool_disabled", errorCode(t, rec))
}

// The human route stays human-only: an agent credential still gets 401
// there, and a human caller without an agent credential cannot use the
// agent route.
func TestS395HumanChatRouteStillRejectsAgentCredentials(t *testing.T) {
	f := newDelegationFixture(t)
	rec := doAgentRequest(t, f.handler, f.senderID, f.senderCred, http.MethodGet, pathAgentsPrefix+f.workerID+"/chat", nil)
	require.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())

	raw := doJSONRaw(t, f.handler, http.MethodGet, peerChatPath(f.workerID), nil)
	require.Equal(t, http.StatusUnauthorized, raw.Code, raw.Body.String())
}
