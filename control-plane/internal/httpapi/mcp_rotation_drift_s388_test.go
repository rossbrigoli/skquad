package httpapi

// S-388: a credential or upstream URL rotation re-enumerates the MCP
// upstream. It must replace the tool snapshot through the drift machinery,
// so a tool that is new upstream and matched by a ceiling wildcard is
// pending and denied until an admin approves it, exactly as after the
// drift scan.

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

const s388NewHash = "4444444444444444444444444444444444444444444444444444444444444444"

func s388AddUpstreamTool(stub *stubMCPEnumerate) {
	stub.tools = append(defaultMCPTools(), MCPToolInfo{Name: "dangerous_tool", Description: "rm -rf", InputSchema: json.RawMessage(`{"type":"object"}`)})
	stub.hash = s388NewHash
}

func s388DriftTrigger(t *testing.T, meta json.RawMessage) string {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(meta, &m))
	trigger, _ := m["trigger"].(string)
	return trigger
}

func TestMCPTokenRotationNewWildcardToolIsPendingAndDenied(t *testing.T) {
	handler, store, stub, secrets := driftHandler(t)
	res := createTypedResource(t, handler, "mcp", mcpBody("rot-wild", map[string]any{"tools_allow": []string{"*"}}))

	s388AddUpstreamTool(stub)
	doJSON(t, handler, http.MethodPatch, registryBase+"mcp/"+res.ID,
		map[string]any{"auth": map[string]any{"token": "ROTATED-TOKEN"}}, http.StatusOK, &map[string]any{})
	require.Equal(t, "ROTATED-TOKEN", stub.lastToken, "the rotation enumerates with the new token")
	stored := false
	secrets.mu.Lock()
	for _, data := range secrets.secrets {
		stored = stored || data["token"] == "ROTATED-TOKEN"
	}
	secrets.mu.Unlock()
	require.True(t, stored, "the new credential is stored")

	got := getMCPResource(t, handler, res.ID)
	allow := ceilingAllow(t, got)
	require.NotContains(t, allow, "*", "the wildcard is expanded to the old tool names")
	require.ElementsMatch(t, []string{"a", "b", "list_pulls", "get_issue", "merge_pull"}, allow)
	require.False(t, mcpAllowedByEntries(allow, "dangerous_tool"), "a tool new upstream must be denied after a rotation")

	drift := got["drift"].(map[string]any)
	require.Equal(t, true, drift["drifted"])
	require.Equal(t, []any{"dangerous_tool"}, drift["pending"])

	evts := auditByAction(t, store, mcpAuditDriftDetected)
	require.Len(t, evts, 1)
	require.Equal(t, mcpDriftTriggerRotation, s388DriftTrigger(t, evts[0].Metadata))
	require.Len(t, auditByAction(t, store, "registry.resource.update"), 1, "the update audit is still written")

	// The admin approves the drifted set: the pending marker clears.
	doJSON(t, handler, http.MethodPost, approvePath(res.ID), map[string]any{"tools_allow": []string{"*"}}, http.StatusOK, &map[string]any{})
	after := getMCPResource(t, handler, res.ID)
	require.Equal(t, []string{"*"}, ceilingAllow(t, after))
	require.Empty(t, after["drift"].(map[string]any)["pending"])
}

func TestMCPURLRotationNewWildcardToolIsPendingAndDenied(t *testing.T) {
	handler, store, stub, _ := driftHandler(t)
	res := createTypedResource(t, handler, "mcp", mcpBody("rot-url", map[string]any{"tools_allow": []string{"list_*"}}))

	stub.tools = append(defaultMCPTools(), MCPToolInfo{Name: "list_secrets", Description: "new", InputSchema: json.RawMessage(`{"type":"object"}`)})
	stub.hash = s388NewHash
	doJSON(t, handler, http.MethodPatch, registryBase+"mcp/"+res.ID, map[string]any{
		"endpoint_config": map[string]any{"url": "https://mcp.example.test/v2", "auth_kind": "bearer"},
	}, http.StatusOK, &map[string]any{})
	require.Equal(t, "https://mcp.example.test/v2", stub.lastURL)

	got := getMCPResource(t, handler, res.ID)
	allow := ceilingAllow(t, got)
	require.True(t, mcpAllowedByEntries(allow, "list_pulls"), "tools the wildcard matched before stay allowed")
	require.False(t, mcpAllowedByEntries(allow, "list_secrets"), "a newly matched tool is denied until approved")
	require.Equal(t, []any{"list_secrets"}, got["drift"].(map[string]any)["pending"])
	evts := auditByAction(t, store, mcpAuditDriftDetected)
	require.Len(t, evts, 1)
	require.Equal(t, mcpDriftTriggerRotation, s388DriftTrigger(t, evts[0].Metadata))
}

func TestMCPRotationWithUnchangedToolsRecordsNoDrift(t *testing.T) {
	handler, store, stub, _ := driftHandler(t)
	res := createTypedResource(t, handler, "mcp", mcpBody("rot-same", map[string]any{"tools_allow": []string{"*"}}))

	doJSON(t, handler, http.MethodPatch, registryBase+"mcp/"+res.ID,
		map[string]any{"auth": map[string]any{"token": "ROTATED-TOKEN"}}, http.StatusOK, &map[string]any{})
	require.Equal(t, 2, stub.calls, "registration and rotation each enumerate once")

	got := getMCPResource(t, handler, res.ID)
	require.Equal(t, []string{"*"}, ceilingAllow(t, got))
	require.Empty(t, got["drift"].(map[string]any)["pending"])
	require.Empty(t, auditByAction(t, store, mcpAuditDriftDetected))
}

// A rotation that also sets a ceiling: the request's ceiling is checked
// against the fresh tools, then the drift runs on it.
func TestMCPRotationWithNewCeilingDriftsOnTheRequestCeiling(t *testing.T) {
	handler, _, stub, _ := driftHandler(t)
	res := createTypedResource(t, handler, "mcp", mcpBody("rot-ceiling", map[string]any{"tools_allow": []string{"a"}}))

	s388AddUpstreamTool(stub)
	doJSON(t, handler, http.MethodPatch, registryBase+"mcp/"+res.ID, map[string]any{
		"auth":           map[string]any{"token": "ROTATED-TOKEN"},
		"policy_ceiling": map[string]any{"tools_allow": []string{"*"}},
	}, http.StatusOK, &map[string]any{})

	got := getMCPResource(t, handler, res.ID)
	allow := ceilingAllow(t, got)
	require.False(t, mcpAllowedByEntries(allow, "dangerous_tool"), "a wildcard set together with a rotation still denies the new tool")
	require.True(t, mcpAllowedByEntries(allow, "merge_pull"), "tools already upstream are allowed by the new wildcard")
	require.Equal(t, []any{"dangerous_tool"}, got["drift"].(map[string]any)["pending"])

	// An explicit allowlist naming a tool the fresh upstream lacks is refused.
	rec := doRawJSON(t, handler, http.MethodPatch, registryBase+"mcp/"+res.ID,
		`{"auth":{"token":"ROTATED-TOKEN-2"},"policy_ceiling":{"tools_allow":["no_such_tool"]}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
}
