package kube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rossbrigoli/skquad/control-plane/internal/domain"
	"github.com/rossbrigoli/skquad/control-plane/internal/storage"
)

// S-375 (docs/browser-per-agent.md): spec.browser is emitted exactly when
// the outbox worker marked the agent for a browser pod.
func TestUpsertAgentEmitsBrowserOnlyForBrowserPod(t *testing.T) {
	t.Parallel()

	for _, want := range []bool{false, true} {
		var gotBody map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusOK)
		}))
		writer := &CRWriter{
			baseURL:      server.URL,
			namespace:    testNamespace,
			groupVersion: testAPIVersion,
			agentImage:   runtimeImageRef,
			token:        testToken,
			client:       server.Client(),
		}
		agent := &domain.Agent{ID: "agent-br", SquadID: testSquadName, Role: "coder", BrowserPod: want}
		if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
			t.Fatal(err)
		}
		server.Close()
		spec := gotBody["spec"].(map[string]any)
		got, ok := spec["browser"]
		if ok != want {
			t.Fatalf("BrowserPod=%v: spec.browser present = %v (%v)", want, ok, got)
		}
		if ok {
			if m, isMap := got.(map[string]any); !isMap || len(m) != 0 {
				t.Fatalf("spec.browser = %#v, want an empty object", got)
			}
		}
	}
}

func TestUpsertAgentEmitsBrowserEpochFromChatReset(t *testing.T) {
	t.Parallel()

	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	writer := &CRWriter{baseURL: server.URL, namespace: testNamespace, groupVersion: testAPIVersion, agentImage: runtimeImageRef, token: testToken, client: server.Client()}

	reset := time.Date(2026, 12, 12, 9, 30, 0, 123456789, time.FixedZone("x", 3600))
	agent := &domain.Agent{ID: "agent-ep", SquadID: testSquadName, Role: "coder", BrowserPod: true, ChatResetAt: reset}
	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	browser := gotBody["spec"].(map[string]any)["browser"].(map[string]any)
	if browser["epoch"] != "2026-12-12T08:30:00.123456789Z" {
		t.Fatalf("spec.browser.epoch = %v, want the reset time in UTC", browser["epoch"])
	}

	// No browser pod: no epoch either, even after a reset.
	agent.BrowserPod = false
	if err := writer.UpsertAgent(context.Background(), agent, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := gotBody["spec"].(map[string]any)["browser"]; ok {
		t.Fatal("spec.browser emitted without a browser pod")
	}
}

func mcpResource(name, endpointConfig string, status domain.ResourceStatus) *domain.RegistryResource {
	return &domain.RegistryResource{
		Type:           domain.ResMCP,
		Name:           name,
		Manifest:       []byte(`{}`),
		EndpointConfig: []byte(endpointConfig),
		Status:         status,
	}
}

// drainOneAgent runs the outbox once and returns the single agent upsert
// it applied.
func drainOneAgent(ctx context.Context, t *testing.T, store *storage.MemoryStore, step string) *domain.Agent {
	t.Helper()
	writer := &capturingOutboxWriter{}
	if _, err := ProcessOutboxOnce(ctx, store, writer); err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	if len(writer.agents) != 1 {
		t.Fatalf("%s: agent upserts = %d, want 1", step, len(writer.agents))
	}
	return writer.agents[0]
}

func TestProcessOutboxOnceDerivesBrowserPod(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := storage.NewMemoryStore()
	user, err := store.UpsertUser(ctx, &domain.User{Email: "br-worker@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	squad, err := store.CreateSquad(ctx, &domain.Squad{Name: "BR Squad", OwnerID: user.ID, Namespace: "squad-br"})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.CreateAgent(ctx, &domain.Agent{SquadID: squad.ID, Name: "Surfer"})
	if err != nil {
		t.Fatal(err)
	}
	plainMCP, err := store.CreateResource(ctx, mcpResource("search", `{"url":"http://search.example/mcp"}`, domain.ResourceActive))
	if err != nil {
		t.Fatal(err)
	}
	oldBrowser, err := store.CreateResource(ctx, mcpResource("old-browser", `{"driver":"browser"}`, domain.ResourceDeprecated))
	if err != nil {
		t.Fatal(err)
	}
	browser, err := store.CreateResource(ctx, mcpResource("browser", `{"driver":"Browser"}`, domain.ResourceActive))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ProcessOutboxOnce(ctx, store, &capturingOutboxWriter{}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentApplied, "true", "test"); err != nil {
		t.Fatal(err)
	}

	// A plain mcp grant, a deprecated browser and a stale grant are not a browser.
	if err := store.SetAgentPermissions(ctx, agent.ID, []domain.AgentPermission{
		{ResourceType: domain.ResMCP, ResourceID: plainMCP.ID, GrantedBy: user.ID},
		{ResourceType: domain.ResMCP, ResourceID: oldBrowser.ID, GrantedBy: user.ID},
		{ResourceType: domain.ResMCP, ResourceID: "deleted-resource-id", GrantedBy: user.ID},
	}); err != nil {
		t.Fatal(err)
	}
	if got := drainOneAgent(ctx, t, store, "no browser"); got.BrowserPod {
		t.Fatal("BrowserPod = true for plain, deprecated and stale grants")
	}

	// Granting the active browser turns it on (driver match ignores case).
	if err := store.GrantAgentPermission(ctx, &domain.AgentPermission{
		AgentID: agent.ID, ResourceType: domain.ResMCP, ResourceID: browser.ID, GrantedBy: user.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if got := drainOneAgent(ctx, t, store, "grant"); !got.BrowserPod {
		t.Fatal("BrowserPod = false after granting an active browser resource")
	}

	// Mode off (read at apply time, not from env): no browser pod.
	if err := store.SetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentApplied, "false", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnqueueAllAgentUpserts(ctx); err != nil {
		t.Fatal(err)
	}
	if got := drainOneAgent(ctx, t, store, "mode off"); got.BrowserPod {
		t.Fatal("BrowserPod = true with per-agent mode off")
	}
	if err := store.SetPlatformSetting(ctx, domain.PlatformSettingBrowserPerAgentApplied, "true", "test"); err != nil {
		t.Fatal(err)
	}

	// Chat reset re-syncs the agent, so its browser epoch reaches the CR.
	if _, _, err := store.ResetAgentChat(ctx, agent.ID, squad.ID, "", nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	if got := drainOneAgent(ctx, t, store, "chat reset"); got.ChatResetAt.IsZero() || !got.BrowserPod {
		t.Fatalf("chat reset upsert: reset=%v browserPod=%v", got.ChatResetAt, got.BrowserPod)
	}

	// A metadata-only edit (the MCP drift scan) does not re-sync grantees.
	fresh, err := store.GetResource(ctx, domain.ResMCP, browser.ID)
	if err != nil {
		t.Fatal(err)
	}
	fresh.ToolsHash = "new-hash"
	if _, err := store.UpdateResource(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	noop := &capturingOutboxWriter{}
	if _, err := ProcessOutboxOnce(ctx, store, noop); err != nil {
		t.Fatal(err)
	}
	if len(noop.agents) != 0 {
		t.Fatalf("tools-only resource update re-synced %d agents, want 0", len(noop.agents))
	}

	// Deprecating the resource re-syncs the agent and turns it off.
	if err := store.DeprecateResource(ctx, domain.ResMCP, browser.ID); err != nil {
		t.Fatal(err)
	}
	if got := drainOneAgent(ctx, t, store, "deprecate"); got.BrowserPod {
		t.Fatal("BrowserPod = true after the browser resource was deprecated")
	}
}
