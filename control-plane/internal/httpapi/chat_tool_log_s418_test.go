package httpapi

// S-418: the chat tool-call log and the task subagent snapshot are reduced
// on write, so a secret in a tool's arguments or text never reaches
// messages.payload or the stored snapshot, whatever the runtime sent.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
)

var (
	s418Token = "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"
	s418AWS   = "AKIA" + "ABCDEFGHIJKLMNOP"
	s418SK    = "sk-" + "Zy9Xw8Vu7Ts6Rq5Po4Nm3"
)

// A payload as a runtime older than S-418 sent it: raw arguments, raw
// result text, and the subagent thread with JSON-string arguments.
func s418OldRuntimePayload() map[string]any {
	return map[string]any{
		"message":        "Done.",
		"context_tokens": 1234,
		"tool_calls": []any{
			map[string]any{
				"name":      "exec",
				"arguments": map[string]any{"command": "curl -H 'Authorization: Bearer " + s418Token + "' https://api.example.test"},
				"ok":        true,
				"result":    "HTTP 200 token=" + s418Token,
				"extra":     "dropped " + s418SK,
			},
			map[string]any{
				"name":      "write",
				"arguments": map[string]any{"path": "creds.env", "content": "AWS_ACCESS_KEY_ID=" + s418AWS},
				"ok":        true,
				"result":    "wrote creds.env",
			},
			map[string]any{
				"name":      "spawn_subagent",
				"arguments": map[string]any{"task": "use " + s418SK},
				"ok":        true,
				"result":    "ok",
				"subagent": map[string]any{
					"thread": []any{
						map[string]any{"role": "user", "content": "use " + s418SK},
						map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
							map[string]any{"name": "exec", "arguments": `{"command": "echo ` + s418SK + `"}`},
						}},
						map[string]any{"role": "tool", "name": "exec", "ok": true, "content": "printed " + s418SK},
					},
					"turns": 2,
					"steps": []any{"exec"},
				},
			},
		},
	}
}

func TestSanitizeChatToolLogDropsRawArgumentsAndRedactsText(t *testing.T) {
	raw, err := json.Marshal(s418OldRuntimePayload())
	require.NoError(t, err)
	out := sanitizeChatToolLog(raw)

	for _, secret := range []string{s418Token, s418AWS, s418SK, "curl -H", "AWS_ACCESS_KEY_ID"} {
		require.NotContains(t, string(out), secret)
	}
	var got struct {
		Message       string           `json:"message"`
		ContextTokens int              `json:"context_tokens"`
		ToolCalls     []map[string]any `json:"tool_calls"`
	}
	require.NoError(t, json.Unmarshal(out, &got))
	require.Equal(t, "Done.", got.Message, "other payload keys stay")
	require.Equal(t, 1234, got.ContextTokens)
	require.Len(t, got.ToolCalls, 3)

	execEntry := got.ToolCalls[0]
	require.Equal(t, map[string]any{}, execEntry["arguments"], "raw exec arguments carry no allowlisted field")
	require.Equal(t, "HTTP 200 token="+toolEventRedacted, execEntry["result"])
	require.NotContains(t, execEntry, "extra", "keys outside the rules are dropped")

	require.Equal(t, map[string]any{"path": "creds.env"}, got.ToolCalls[1]["arguments"])

	sub := got.ToolCalls[2]["subagent"].(map[string]any)
	thread := sub["thread"].([]any)
	require.Len(t, thread, 3)
	require.Equal(t, "use "+toolEventRedacted, thread[0].(map[string]any)["content"])
	calls := thread[1].(map[string]any)["tool_calls"].([]any)
	require.Equal(t, map[string]any{}, calls[0].(map[string]any)["arguments"], "a JSON-string argument set keeps nothing")
	require.Equal(t, "printed "+toolEventRedacted, thread[2].(map[string]any)["content"])
	require.Equal(t, []any{"exec"}, sub["steps"])
}

// The fields an S-418 runtime sends survive the second pass unchanged.
func TestSanitizeChatToolLogKeepsAllowlistedFields(t *testing.T) {
	payload := `{"message":"ok","tool_calls":[` +
		`{"name":"exec","arguments":{"argv0":"curl","cmd_bytes":80,"exit_code":0,"timed_out":false},"ok":true,"result":"HTTP 200"},` +
		`{"name":"read","arguments":{"path":"src/main.go","bytes":120},"ok":true,"result":"package main"},` +
		`{"name":"github.list_pulls","arguments":{},"ok":false,"result":"denied"}]}`
	out := sanitizeChatToolLog(json.RawMessage(payload))
	var got struct {
		ToolCalls []map[string]any `json:"tool_calls"`
	}
	require.NoError(t, json.Unmarshal(out, &got))
	require.Equal(t, map[string]any{"argv0": "curl", "cmd_bytes": float64(80), "exit_code": float64(0), "timed_out": false}, got.ToolCalls[0]["arguments"])
	require.Equal(t, map[string]any{"path": "src/main.go", "bytes": float64(120)}, got.ToolCalls[1]["arguments"])
	require.Equal(t, "github.list_pulls", got.ToolCalls[2]["name"])
	require.Equal(t, false, got.ToolCalls[2]["ok"])
}

func TestSanitizeChatToolLogLeavesOtherPayloadsAlone(t *testing.T) {
	for _, payload := range []string{`{"message":"hi"}`, `{}`, `not json`, `{"message":"tool_calls is just a word"}`} {
		require.Equal(t, payload, string(sanitizeChatToolLog(json.RawMessage(payload))))
	}
}

func TestSanitizeSubagentSnapshotKeepsBookkeeping(t *testing.T) {
	snap := `{"thread":[{"role":"tool","name":"exec","ok":true,"content":"key ` + s418SK + `"}],"turns":1,"steps":["exec"],"status":"running"}`
	out := sanitizeSubagentSnapshot([]byte(snap))
	require.NotContains(t, string(out), s418SK)
	var got map[string]any
	require.NoError(t, json.Unmarshal(out, &got))
	require.Equal(t, "running", got["status"], "the snapshot's own keys stay")
	require.Equal(t, "key "+toolEventRedacted, got["thread"].([]any)[0].(map[string]any)["content"])
}

// End to end: an agent posts a chat reply whose log holds secrets; the
// stored message carries none of them.
func TestAgentReplyPayloadStoredWithoutSecrets(t *testing.T) {
	t.Parallel()
	handler, _, _, agent, cred := agentRuntimeSetup(t, "S418 Squad")

	var sent domain.Message
	doAgentJSON(t, handler, agent.ID, cred, http.MethodPost, "/api/v1/agents/me/messages",
		map[string]any{"to_agent_id": agent.ID, "type": "reply", "payload": s418OldRuntimePayload()},
		http.StatusCreated, &sent)
	stored := string(sent.Payload)
	for _, secret := range []string{s418Token, s418AWS, s418SK} {
		require.NotContains(t, stored, secret)
	}
	require.True(t, strings.Contains(stored, `"message":"Done."`), stored)
}
