package httpapi

// S-390 phase 2: the agent endpoints that back one built-in tool refuse
// a call when the tool is off for the agent; POST /messages needs
// send_message for a new send to another agent.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

type gatedRoute struct {
	tool, method, path string
}

func gatedAgentRoutes() []gatedRoute {
	task := "/api/v1/agents/me/tasks/" + uuid.NewString()
	return []gatedRoute{
		{domain.BuiltinToolNotifyOwner, http.MethodPost, "/api/v1/agents/me/notify-owner"},
		{domain.BuiltinToolSendInbox, http.MethodPost, "/api/v1/agents/me/inbox"},
		{domain.BuiltinToolMemorySearch, http.MethodGet, "/api/v1/agents/me/memory/search?q=x"},
		{domain.BuiltinToolCron, http.MethodPost, "/api/v1/agents/me/scheduled-jobs"},
		{domain.BuiltinToolCron, http.MethodGet, "/api/v1/agents/me/scheduled-jobs"},
		{domain.BuiltinToolCron, http.MethodGet, "/api/v1/agents/me/scheduled-jobs/" + uuid.NewString()},
		{domain.BuiltinToolCron, http.MethodDelete, "/api/v1/agents/me/scheduled-jobs/" + uuid.NewString()},
		{domain.BuiltinToolCron, http.MethodPost, "/api/v1/agents/me/scheduled-jobs/" + uuid.NewString() + "/pause"},
		{domain.BuiltinToolCron, http.MethodPost, "/api/v1/agents/me/scheduled-jobs/" + uuid.NewString() + "/resume"},
		{domain.BuiltinToolWaitFor, http.MethodPost, "/api/v1/agents/me/waits"},
		{domain.BuiltinToolWaitFor, http.MethodGet, "/api/v1/agents/me/waits"},
		{domain.BuiltinToolWaitFor, http.MethodGet, "/api/v1/agents/me/waits/" + uuid.NewString()},
		{domain.BuiltinToolWaitFor, http.MethodDelete, "/api/v1/agents/me/waits/" + uuid.NewString()},
		{domain.BuiltinToolBoardCreateTask, http.MethodPost, "/api/v1/agents/me/tasks"},
		{domain.BuiltinToolBoardAssign, http.MethodPatch, task + "/assignee"},
		{domain.BuiltinToolBoardReopen, http.MethodPost, task + "/reopen"},
		{domain.BuiltinToolBoardUnblock, http.MethodPost, task + "/unblock"},
		{domain.BuiltinToolBoardRequestChanges, http.MethodPost, task + "/request-changes"},
		{domain.BuiltinToolBoardApprove, http.MethodPost, task + "/approve"},
	}
}

func errorCodeOf(t *testing.T, body []byte) string {
	t.Helper()
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &out)
	return out.Error.Code
}

func TestGatedAgentRoutesNeedTheirTool(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, token := agentWithCredential(t, e.handler, e.fw, "Gate Squad", "Gate Agent")
	routes := gatedAgentRoutes()

	// Granted (the creation defaults hold every gated tool): the gate
	// lets the call through to the handler, whatever it then answers.
	for _, rt := range routes {
		rec := doAgentRequest(t, e.handler, agentID, token, rt.method, rt.path, map[string]any{})
		code := errorCodeOf(t, rec.Body.Bytes())
		require.NotEqual(t, "tool_not_granted", code, "%s %s", rt.method, rt.path)
		require.NotEqual(t, "tool_disabled", code, "%s %s", rt.method, rt.path)
	}

	// Not granted: 403 tool_not_granted before the handler runs.
	revoke := []string{}
	for _, rt := range routes {
		revoke = append(revoke, rt.tool)
	}
	revokeBuiltins(t, e.handler, agentID, revoke...)
	for _, rt := range routes {
		rec := doAgentRequest(t, e.handler, agentID, token, rt.method, rt.path, map[string]any{})
		require.Equal(t, http.StatusForbidden, rec.Code, "%s %s: %s", rt.method, rt.path, rec.Body.String())
		require.Equal(t, "tool_not_granted", errorCodeOf(t, rec.Body.Bytes()), "%s %s", rt.method, rt.path)
	}

	// Platform flag off: tool_disabled wins over the missing grant.
	off := false
	for _, rt := range routes {
		_, err := e.store.UpdateBuiltinTool(context.Background(), rt.tool, &off, nil, "admin")
		require.NoError(t, err)
	}
	for _, rt := range routes {
		rec := doAgentRequest(t, e.handler, agentID, token, rt.method, rt.path, map[string]any{})
		require.Equal(t, http.StatusForbidden, rec.Code, "%s %s", rt.method, rt.path)
		require.Equal(t, "tool_disabled", errorCodeOf(t, rec.Body.Bytes()), "%s %s", rt.method, rt.path)
	}
}

// The runtime's own loop keeps working without any board grant.
func TestUngatedTaskLoopRoutesIgnoreBoardGrants(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	agentID, token := agentWithCredential(t, e.handler, e.fw, "Loop Squad", "Loop Agent")
	revokeBuiltins(t, e.handler, agentID, domain.BuiltinToolBoardClaim, domain.BuiltinToolBoardComplete, domain.BuiltinToolBoardBlock)
	task := "/api/v1/agents/me/tasks/" + uuid.NewString()
	for _, rt := range []gatedRoute{
		{"", http.MethodGet, "/api/v1/agents/me/tasks"},
		{"", http.MethodPost, "/api/v1/agents/me/tasks/claim"},
		{"", http.MethodPost, task + "/start"},
		{"", http.MethodPost, task + "/complete"},
		{"", http.MethodPost, task + "/block"},
		{"", http.MethodGet, "/api/v1/agents/me/messages"},
		{"", http.MethodGet, "/api/v1/agents/me/peers"},
	} {
		rec := doAgentRequest(t, e.handler, agentID, token, rt.method, rt.path, map[string]any{})
		require.NotEqual(t, "tool_not_granted", errorCodeOf(t, rec.Body.Bytes()), "%s %s", rt.method, rt.path)
	}
}

// peerWithCredential adds a second credentialed agent to squadID.
func peerWithCredential(t *testing.T, e grantsEnv, squadID, name string) (string, string) {
	t.Helper()
	var agent domain.Agent
	doJSON(t, e.handler, http.MethodPost, pathSquadsPrefix+squadID+pathAgents, map[string]any{"name": name, "role": "worker"}, http.StatusCreated, &agent)
	var identity domain.AgentIdentity
	doJSON(t, e.handler, http.MethodPost, pathAgentsPrefix+agent.ID+pathIdentity, nil, http.StatusCreated, &identity)
	tok, ok := e.fw.credentialTokens[identity.CredentialRef]
	require.True(t, ok)
	return agent.ID, tok
}

func TestPostMessageNeedsSendMessageForANewSend(t *testing.T) {
	t.Parallel()
	e := newGrantsEnv(t, nil)
	aID, aTok := agentWithCredential(t, e.handler, e.fw, "Messages Squad", "Asker")
	a, err := e.store.GetAgent(context.Background(), aID)
	require.NoError(t, err)
	bID, bTok := peerWithCredential(t, e, a.SquadID, "Answerer")
	const path = "/api/v1/agents/me/messages"
	msg := func(to string, typ domain.MessageType, corr string) map[string]any {
		body := map[string]any{"to_agent_id": to, "type": typ, "payload": map[string]any{"message": "hi"}}
		if corr != "" {
			body["correlation_id"] = corr
		}
		return body
	}
	post := func(agentID, tok string, body map[string]any) (int, string, domain.Message) {
		rec := doAgentRequest(t, e.handler, agentID, tok, http.MethodPost, path, body)
		var created domain.Message
		_ = json.Unmarshal(rec.Body.Bytes(), &created)
		return rec.Code, errorCodeOf(t, rec.Body.Bytes()), created
	}

	revokeBuiltins(t, e.handler, aID, domain.BuiltinToolSendMessage)

	// A new send to a peer needs the grant.
	code, errCode, _ := post(aID, aTok, msg(bID, domain.MessageConsult, ""))
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "tool_not_granted", errCode)
	// The runtime's self-addressed chat reply does not.
	code, _, _ = post(aID, aTok, msg(aID, domain.MessageReply, uuid.NewString()))
	require.Equal(t, http.StatusCreated, code)
	// A reply naming no consult this agent received is a new send.
	code, errCode, _ = post(aID, aTok, msg(bID, domain.MessageReply, uuid.NewString()))
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "tool_not_granted", errCode)

	// B (granted) consults A, once plainly and once in a chain.
	code, _, consult := post(bID, bTok, msg(aID, domain.MessageConsult, ""))
	require.Equal(t, http.StatusCreated, code)
	chain := uuid.NewString()
	code, _, _ = post(bID, bTok, msg(aID, domain.MessageConsult, chain))
	require.Equal(t, http.StatusCreated, code)

	// A answers both without send_message.
	code, _, _ = post(aID, aTok, msg(bID, domain.MessageReply, consult.ID))
	require.Equal(t, http.StatusCreated, code)
	code, _, _ = post(aID, aTok, msg(bID, domain.MessageReply, chain))
	require.Equal(t, http.StatusCreated, code)
	// The carve-out covers replies only, not a new consult in that chain.
	code, errCode, _ = post(aID, aTok, msg(bID, domain.MessageConsult, consult.ID))
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "tool_not_granted", errCode)

	// The consult must have been RECEIVED by the sender of the reply: B,
	// once revoked, cannot reply to A citing the consult B itself sent.
	revokeBuiltins(t, e.handler, bID, domain.BuiltinToolSendMessage)
	code, errCode, _ = post(bID, bTok, msg(aID, domain.MessageReply, consult.ID))
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "tool_not_granted", errCode)

	// Platform flag off: tool_disabled for a new send; replies still pass.
	off := false
	_, err = e.store.UpdateBuiltinTool(context.Background(), domain.BuiltinToolSendMessage, &off, nil, "admin")
	require.NoError(t, err)
	code, errCode, _ = post(aID, aTok, msg(bID, domain.MessageConsult, ""))
	require.Equal(t, http.StatusForbidden, code)
	require.Equal(t, "tool_disabled", errCode)
	code, _, _ = post(aID, aTok, msg(bID, domain.MessageReply, consult.ID))
	require.Equal(t, http.StatusCreated, code)
}
