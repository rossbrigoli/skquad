package httpapi

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
	"github.com/stretchr/testify/require"
)

// pinnedBrowserToolsHash is the gateway's CanonicalToolSetHash over the
// pinned set (computed with tool-gateway/internal/drivers/mcp), and the
// pinned set equals TOOLS in browser-service/src/server.ts. A live
// enumeration of the shared service therefore has the same hash.
const pinnedBrowserToolsHash = "ad0233f517031b86f4923fde19de82eee36c21f172069011f51459bf7ffc7018"

func TestPinnedBrowserSnapshotMatchesGatewayHash(t *testing.T) {
	snap, err := pinnedBrowserSnapshot()
	require.NoError(t, err)
	require.Len(t, snap.Tools, 6)
	require.Equal(t, pinnedBrowserToolsHash, snap.Hash)
	names := map[string]bool{}
	for _, tl := range snap.Tools {
		names[tl.Name] = true
	}
	for _, n := range []string{"browser.navigate", "browser.click", "browser.type", "browser.screenshot", "browser.extract", "browser.close_session"} {
		require.True(t, names[n], n)
	}
}

func TestCanonicalToolSetHashIsOrderIndependent(t *testing.T) {
	snap, err := pinnedBrowserSnapshot()
	require.NoError(t, err)
	rev := make([]MCPToolInfo, len(snap.Tools))
	for i, tl := range snap.Tools {
		rev[len(rev)-1-i] = tl
	}
	h, err := canonicalToolSetHash(rev)
	require.NoError(t, err)
	require.Equal(t, snap.Hash, h)
	rev[0].Description += "!"
	h2, err := canonicalToolSetHash(rev)
	require.NoError(t, err)
	require.NotEqual(t, snap.Hash, h2)
}

// Per-agent mode: a browser resource registers against the pinned set
// without reaching any upstream; other MCP resources still enumerate.
func TestPerAgentBrowserRegistrationUsesPinnedTools(t *testing.T) {
	store := storage.NewMemoryStore()
	secrets := newFakeResourceSecretStore()
	stub := &stubMCPEnumerate{tools: defaultMCPTools(), hash: fakeMCPHash}
	cfg := testConfig()
	cfg.BrowserPerAgent = true
	handler := newServer(cfg, store, serverDeps{resourceSecrets: secrets, mcpEnumerate: stub})

	res := createTypedResource(t, handler, "mcp", browserBody("pa-browser", map[string]any{"max_pages": 20}))
	require.Equal(t, 0, stub.calls, "no live enumeration for a browser resource in per-agent mode")
	require.Equal(t, pinnedBrowserToolsHash, res.ToolsHash)
	require.NotNil(t, res.ToolsEnumeratedAt)
	var tools []MCPToolInfo
	require.NoError(t, json.Unmarshal(res.ToolsSnapshot, &tools))
	require.Len(t, tools, 6)

	createTypedResource(t, handler, "mcp", mcpBody("pa-gh", map[string]any{"tools_allow": []string{"list_pulls"}}))
	require.Equal(t, 1, stub.calls, "non-browser MCP resources still enumerate live")

	// Drift scan: the browser resource is checked against the pinned set
	// (no upstream call, no drift); the other resource enumerates.
	drifted, err := ScanMCPDriftOnce(context.Background(), store, withPinnedBrowserTools(stub, true), secrets)
	require.NoError(t, err)
	require.Equal(t, 0, drifted)
	require.Equal(t, 2, stub.calls, "only the non-browser resource re-enumerated")
}

// Flag off: browser resources keep enumerating the shared service.
func TestSharedModeBrowserRegistrationStillEnumerates(t *testing.T) {
	handler, stub := browserRegHandler()
	createTypedResource(t, handler, "mcp", browserBody("shared-browser", map[string]any{}))
	require.Equal(t, 1, stub.calls)
	require.Same(t, stub, withPinnedBrowserTools(stub, false).(*stubMCPEnumerate))
}
