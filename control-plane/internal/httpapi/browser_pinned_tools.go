package httpapi

// Pinned browser tool snapshot (S-375, docs/browser-per-agent.md §3.1).
//
// With per-agent browser pods there is no shared browser service to
// enumerate: each agent's pod exists only while that agent holds a grant
// and is awake. A browser-driver resource has a fixed tool set, so in
// per-agent mode registration and the MCP drift scan use this pinned
// snapshot instead of a live tools/list. With the flag off nothing
// changes: both still enumerate the shared service through the gateway.
//
// pinnedBrowserToolsJSON mirrors TOOLS in browser-service/src/server.ts
// (names, descriptions, input schemas). Keep the two in step: the hash is
// computed with the gateway's canonical algorithm, so a pinned set equal
// to the service's tools/list has the same hash as a live enumeration
// and switching modes raises no false drift.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/egresspolicy"
)

const pinnedBrowserToolsJSON = `[
 {"name":"browser.navigate","description":"Navigate the session page to an http(s) URL (subject to the navigation ceiling).",
  "inputSchema":{"type":"object","properties":{"session":{"type":"string","description":"Session token injected by the gateway driver."},"url":{"type":"string","description":"http/https URL"}},"required":["session","url"]}},
 {"name":"browser.click","description":"Click a CSS selector on the current page.",
  "inputSchema":{"type":"object","properties":{"session":{"type":"string","description":"Session token injected by the gateway driver."},"selector":{"type":"string","description":"CSS selector"}},"required":["session","selector"]}},
 {"name":"browser.type","description":"Type text into a CSS selector on the current page.",
  "inputSchema":{"type":"object","properties":{"session":{"type":"string","description":"Session token injected by the gateway driver."},"selector":{"type":"string","description":"CSS selector"},"text":{"type":"string","description":"Text to type"},"submit":{"type":"boolean","description":"Press Enter after typing"}},"required":["session","selector","text"]}},
 {"name":"browser.screenshot","description":"PNG screenshot of the page (capped by max_screenshot_bytes).",
  "inputSchema":{"type":"object","properties":{"session":{"type":"string","description":"Session token injected by the gateway driver."},"full_page":{"type":"boolean","description":"Full-page capture"}},"required":["session"]}},
 {"name":"browser.extract","description":"Visible body text of the current page (≤ 200 KB, untrusted).",
  "inputSchema":{"type":"object","properties":{"session":{"type":"string","description":"Session token injected by the gateway driver."}},"required":["session"]}},
 {"name":"browser.close_session","description":"Close the session and destroy its browser context.",
  "inputSchema":{"type":"object","properties":{"session":{"type":"string","description":"Session token injected by the gateway driver."}},"required":["session"]}}
]`

// pinnedBrowserEnumerator marks an enumerate client whose browser-driver
// resources use the pinned snapshot (per-agent mode). Other resources
// enumerate through the wrapped client as before.
type pinnedBrowserEnumerator struct {
	MCPEnumerateClient
}

// withPinnedBrowserTools wraps enum when per-agent mode is on.
func withPinnedBrowserTools(enum MCPEnumerateClient, perAgent bool) MCPEnumerateClient {
	if enum == nil || !perAgent {
		return enum
	}
	if _, already := enum.(pinnedBrowserEnumerator); already {
		return enum
	}
	return pinnedBrowserEnumerator{enum}
}

// usesPinnedBrowserTools: this resource is enumerated from the pinned set.
func usesPinnedBrowserTools(enum MCPEnumerateClient, resource *domain.RegistryResource) bool {
	_, pinned := enum.(pinnedBrowserEnumerator)
	return pinned && resource != nil && egresspolicy.IsBrowserConfig(resource.EndpointConfig)
}

// enumerateResource returns the pinned set for a browser resource in
// per-agent mode, otherwise a live enumeration through the gateway.
func enumerateResource(ctx context.Context, enum MCPEnumerateClient, resource *domain.RegistryResource, upstream, token string, allowPrivate bool) (*MCPEnumerateResult, error) {
	if usesPinnedBrowserTools(enum, resource) {
		return pinnedBrowserSnapshot()
	}
	return enum.Enumerate(ctx, resource.ID, upstream, token, allowPrivate)
}

// pinnedBrowserSnapshot is the pinned tool set and its canonical hash.
func pinnedBrowserSnapshot() (*MCPEnumerateResult, error) {
	var tools []MCPToolInfo
	if err := json.Unmarshal([]byte(pinnedBrowserToolsJSON), &tools); err != nil {
		return nil, fmt.Errorf("pinned browser tools: %w", err)
	}
	hash, err := canonicalToolSetHash(tools)
	if err != nil {
		return nil, err
	}
	return &MCPEnumerateResult{Tools: tools, Hash: hash}, nil
}

// canonicalToolSetHash reproduces the gateway's normative algorithm
// (tool-gateway/internal/drivers/mcp/enumerate.go CanonicalToolSetHash):
// tools sorted by name, each as {"name","description","inputSchema"} with
// the schema's keys sorted at every level and numbers kept verbatim,
// joined by "\n", SHA-256, lowercase hex.
func canonicalToolSetHash(tools []MCPToolInfo) (string, error) {
	sorted := make([]MCPToolInfo, len(tools))
	copy(sorted, tools)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	parts := make([]string, 0, len(sorted))
	for _, tl := range sorted {
		schema := json.RawMessage("{}")
		if len(bytes.TrimSpace(tl.InputSchema)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(tl.InputSchema))
			dec.UseNumber()
			var v any
			if err := dec.Decode(&v); err != nil {
				return "", fmt.Errorf("uncanonical inputSchema for tool %q", tl.Name)
			}
			b, err := json.Marshal(v)
			if err != nil {
				return "", fmt.Errorf("uncanonical inputSchema for tool %q", tl.Name)
			}
			schema = b
		}
		entry := struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		}{Name: tl.Name, Description: tl.Description, InputSchema: schema}
		b, err := json.Marshal(entry)
		if err != nil {
			return "", fmt.Errorf("canonicalizing tool %q", tl.Name)
		}
		parts = append(parts, string(b))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:]), nil
}
