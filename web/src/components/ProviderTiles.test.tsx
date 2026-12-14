// S-230/S-416: AI provider cards: liveness dot, latency and rolling
// 30-day cost on one line, per-model usage in the hover text,
// offline/inactive degradation. Node-env static render, same pattern as AgentTiles.test.tsx.
import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { ProviderTile, ProviderTilesGrid, providerTileClass, providerTileMeta, providerTileTitle } from "./ProviderTiles";
import type { DashboardProvider } from "../lib/dashboard";
import type { ProviderUsage } from "../lib/usage";

const online: DashboardProvider = { id: "p1", name: "OpenAI", kind: "openai", status: "active", online: true, latency_ms: 42 };
const offline: DashboardProvider = { id: "p2", name: "Local", kind: "ollama", status: "active", online: false, error: "timeout" };
const deprecated: DashboardProvider = { id: "p3", name: "Old", kind: "openai", status: "deprecated", online: true };

const usage: ProviderUsage = {
  provider_id: "p1",
  provider_name: "OpenAI",
  cost: 25.36,
  tokens: 12000,
  models: [
    { model: "gpt-4.1-mini", cost: 0.29, tokens: 9000 },
    { model: "gpt-6-astra", cost: 25.07, tokens: 3000 },
  ],
};

describe("providerTileClass (S-230)", () => {
  it("online tiles carry the online modifier", () => {
    expect(providerTileClass(true)).toBe("provider-tile provider-tile--online");
  });
  it("offline tiles carry no modifier", () => {
    expect(providerTileClass(false)).toBe("provider-tile");
  });
});

describe("providerTileMeta (S-416)", () => {
  it("a live provider shows its latency and 30-day cost", () => {
    expect(providerTileMeta(online, usage, "USD")).toBe("42 ms · $25.36");
  });
  it("a provider without usage shows a zero cost", () => {
    expect(providerTileMeta({ ...online, latency_ms: undefined }, undefined, "USD")).toBe("$0.00");
  });
  it("offline and inactive providers say so in words", () => {
    expect(providerTileMeta(offline, undefined, "USD")).toBe("offline · $0.00");
    expect(providerTileMeta(deprecated, undefined, "USD")).toBe("inactive · $0.00");
  });
});

describe("ProviderTile (S-416 one-line card)", () => {
  it("online provider: green dot, name, latency and cost; models in the hover text", () => {
    const html = renderToStaticMarkup(createElement(ProviderTile, { provider: online, usageRow: usage, currency: "USD" }));
    expect(html).toContain("provider-tile--online");
    expect(html).toContain("provider-tile-dot is-online");
    expect(html).toContain('aria-label="OpenAI, online"');
    expect(html).toContain("42 ms · $25.36");
    const title = providerTileTitle(online, usage, "USD");
    expect(title).toContain("Last 30 days: $25.36 · 12K tokens");
    expect(title).toContain("gpt-6-astra: $25.07");
  });

  it("offline provider: no online modifier, the error in the hover text", () => {
    const html = renderToStaticMarkup(createElement(ProviderTile, { provider: offline, usageRow: undefined, currency: "USD" }));
    expect(html).not.toContain("provider-tile--online");
    expect(html).toContain("provider-tile-dot is-offline");
    expect(html).toContain("offline · $0.00");
    const title = providerTileTitle(offline, undefined, "USD");
    expect(title).toContain("Error: timeout");
    expect(title).toContain("No usage in the last 30 days");
  });

  it("a provider that refuses its key says Auth failed, not online (S-429)", () => {
    const rejected: DashboardProvider = {
      id: "p4", name: "Anthropic", kind: "anthropic", status: "active", online: false,
      health: "auth_failed", latency_ms: 300, error: "provider rejected the API key",
    };
    const html = renderToStaticMarkup(createElement(ProviderTile, { provider: rejected, usageRow: undefined, currency: "USD" }));
    expect(html).not.toContain("provider-tile--online");
    expect(html).toContain("provider-tile-dot is-offline");
    expect(html).toContain("Auth failed · $0.00");
    expect(html).toContain('aria-label="Anthropic, Auth failed"');
    expect(providerTileTitle(rejected, undefined, "USD")).toContain("Error: provider rejected the API key");
    expect(providerTileMeta({ ...rejected, health: "unreachable" }, undefined, "USD")).toBe("Unreachable · $0.00");
    expect(providerTileMeta({ ...rejected, health: "timeout" }, undefined, "USD")).toBe("Timed out · $0.00");
  });

  it("deprecated provider is never shown as online (lifecycle beats liveness)", () => {
    const html = renderToStaticMarkup(createElement(ProviderTile, { provider: deprecated, usageRow: undefined, currency: "USD" }));
    expect(html).not.toContain("provider-tile--online");
    expect(html).toContain("inactive · $0.00");
  });
});

describe("ProviderTilesGrid (S-230)", () => {
  it("renders one card per provider wired to the usage map", () => {
    const map = new Map([[ "p1", usage ]]);
    const html = renderToStaticMarkup(
      createElement(ProviderTilesGrid, { providers: [online, offline], usageMap: map, currency: "USD" }),
    );
    expect(html).toContain('class="provider-tile-grid"');
    expect(html).not.toContain('class="agent-tile-grid"');
    expect((html.match(/class="provider-tile[ "]/g) ?? []).length).toBe(2);
    expect(html).toContain("provider-tile--online");
  });
});
