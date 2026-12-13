// S-401: AI models tab helpers (landscape geometry, labels, colours).
import { describe, expect, it } from "vitest";
import type { AIProvider } from "./api";
import {
  agentCount,
  buildLandscape,
  decadeDomain,
  decadeTicks,
  dotRadius,
  formatPerMillion,
  formatTokens,
  latencyLabel,
  logPosition,
  pricePair,
  providerColors,
  providerHost,
  providerKindLabel,
  providerSummary,
  supportsLabel,
  usedByLabel,
  type AIModelWithUsage,
  type ModelBinding,
} from "./modelLandscape";
import { healthFromProbe } from "./useProviderHealth";

function provider(id: string, name = id, status = "active"): AIProvider {
  return { id, name, kind: "openai", base_url: `https://${id}.example/v1`, status };
}

function model(id: string, providerId: string, over: Partial<AIModelWithUsage> = {}): AIModelWithUsage {
  return {
    id,
    provider_id: providerId,
    display_name: id.toUpperCase(),
    model_name: id,
    context_window: 200_000,
    supports_tools: true,
    supports_vision: false,
    pricing: { input_per_1m: 3, output_per_1m: 15 },
    long_context_threshold_tokens: 0,
    status: "active",
    ...over,
  };
}

const bind = (name: string, slot = "primary", id = name): ModelBinding => ({
  agent_id: id,
  agent_name: name,
  squad_id: "s1",
  slot,
});

describe("formatTokens", () => {
  it("renders compact token counts", () => {
    expect(formatTokens(0)).toBe("—");
    expect(formatTokens(512)).toBe("512");
    expect(formatTokens(8192)).toBe("8.2K");
    expect(formatTokens(200_000)).toBe("200K");
    expect(formatTokens(262_144)).toBe("262K");
    expect(formatTokens(1_000_000)).toBe("1M");
    expect(formatTokens(1_048_576)).toBe("1M");
    expect(formatTokens(2_500_000)).toBe("2.5M");
  });
});

describe("formatPerMillion", () => {
  it("renders prices, free and missing", () => {
    expect(formatPerMillion(undefined)).toBe("—");
    expect(formatPerMillion("")).toBe("—");
    expect(formatPerMillion(-1)).toBe("—");
    expect(formatPerMillion(0)).toBe("Free");
    expect(formatPerMillion("2.50")).toBe("$2.50");
    expect(formatPerMillion(15)).toBe("$15.00");
    expect(formatPerMillion(0.015)).toBe("$0.015");
  });
});

describe("usedByLabel and agentCount", () => {
  it("distinguishes an old control plane from no bindings", () => {
    expect(usedByLabel(undefined)).toBe("—");
    expect(usedByLabel([])).toBe("No agents");
    expect(agentCount(undefined)).toBe(0);
  });

  it("names up to two agents, marks fallbacks and counts the rest", () => {
    expect(usedByLabel([bind("Sherlock")])).toBe("Sherlock");
    expect(usedByLabel([bind("Sherlock"), bind("Groot", "fallback")])).toBe("Sherlock, Groot (fallback)");
    expect(usedByLabel([bind("A"), bind("B"), bind("C"), bind("D")])).toBe("A, B +2");
  });

  it("says when a model is only a fallback", () => {
    expect(usedByLabel([bind("A", "fallback"), bind("B", "fallback")])).toBe("Fallback for 2 agents");
    expect(usedByLabel([bind("A", "fallback")])).toBe("Fallback for 1 agent");
  });

  it("counts an agent bound in both slots once", () => {
    expect(agentCount([bind("A", "primary", "a1"), bind("A", "fallback", "a1"), bind("B")])).toBe(2);
  });
});

describe("pricePair and providerSummary", () => {
  it("renders in / out prices", () => {
    expect(pricePair(model("m", "p"))).toBe("$3.00 / $15.00");
    expect(pricePair(model("m", "p", { pricing: { input_per_1m: 0.13 } }))).toBe("$0.13 / —");
  });

  it("summarises a provider's models and agents", () => {
    expect(providerSummary([model("a", "p"), model("b", "p")])).toBe("2 models");
    expect(providerSummary([model("a", "p", { used_by: [] })])).toBe("1 model · unused");
    expect(
      providerSummary([
        model("a", "p", { used_by: [bind("X", "primary", "x")] }),
        model("b", "p", { used_by: [bind("X", "fallback", "x"), bind("Y", "primary", "y")] }),
      ]),
    ).toBe("2 models · 2 agents");
  });
});

describe("supportsLabel", () => {
  it("lists tools and vision", () => {
    expect(supportsLabel(model("m", "p"))).toEqual(["Tools"]);
    expect(supportsLabel(model("m", "p", { supports_vision: true }))).toEqual(["Tools", "Vision"]);
    expect(supportsLabel(model("m", "p", { supports_tools: false }))).toEqual([]);
  });
});

describe("providerColors", () => {
  it("assigns slots in provider order to providers with models only", () => {
    const colors = providerColors([provider("a"), provider("b"), provider("c")], [model("m1", "c"), model("m2", "a")]);
    expect(colors.get("a")).toBe("var(--series-1)");
    expect(colors.has("b")).toBe(false);
    expect(colors.get("c")).toBe("var(--series-2)");
  });

  it("folds providers past the eighth slot into Other", () => {
    const providers = Array.from({ length: 10 }, (_, i) => provider(`p${i}`));
    const colors = providerColors(providers, providers.map((p) => model(`m-${p.id}`, p.id)));
    expect(colors.get("p6")).toBe("var(--series-7)");
    expect(colors.get("p7")).toBe("var(--series-other)");
    expect(colors.get("p9")).toBe("var(--series-other)");
  });
});

describe("log scale helpers", () => {
  it("widens domains to whole decades", () => {
    expect(decadeDomain([128_000, 1_000_000], [1, 10])).toEqual([100_000, 1_000_000]);
    expect(decadeDomain([0.02, 15], [1, 10])).toEqual([0.01, 100]);
    expect(decadeDomain([10], [1, 10])).toEqual([10, 100]);
    expect(decadeDomain([], [1, 10])).toEqual([1, 10]);
    expect(decadeTicks([0.01, 100])).toEqual([0.01, 0.1, 1, 10, 100]);
  });

  it("maps values onto [0, 1] and clamps", () => {
    expect(logPosition(100, [10, 1000])).toBeCloseTo(0.5);
    expect(logPosition(1, [10, 1000])).toBe(0);
    expect(logPosition(5000, [10, 1000])).toBe(1);
  });

  it("grows dots with the agent count, capped", () => {
    expect(dotRadius(0)).toBe(5);
    expect(dotRadius(1)).toBeGreaterThan(dotRadius(0));
    expect(dotRadius(4)).toBeGreaterThan(dotRadius(1));
    expect(dotRadius(1000)).toBe(16);
  });
});

describe("buildLandscape", () => {
  it("plots active priced models, lists the rest, and puts free models on the band", () => {
    const providers = [provider("p1", "Cloud"), provider("p2", "Local")];
    const models = [
      model("big", "p1", { context_window: 1_000_000, pricing: { output_per_1m: 50 }, used_by: [bind("A"), bind("B")] }),
      model("free", "p2", { context_window: 128_000, pricing: { output_per_1m: 0 } }),
      model("nocontext", "p1", { context_window: 0 }),
      model("noprice", "p1", { pricing: null }),
      model("old", "p1", { status: "deprecated" }),
    ];
    const l = buildLandscape(providers, models);
    expect(l.points.map((p) => p.id)).toEqual(["big", "free"]);
    expect(l.unplotted).toEqual(["NOCONTEXT", "NOPRICE"]);
    const big = l.points[0];
    expect(big).toMatchObject({ providerName: "Cloud", agents: 2, usedBy: "A, B", free: false, color: "var(--series-1)" });
    expect(l.points[1]).toMatchObject({ free: true, providerName: "Local", color: "var(--series-2)" });
    expect(l.legend).toEqual([
      { id: "p1", name: "Cloud", color: "var(--series-1)", count: 1 },
      { id: "p2", name: "Local", color: "var(--series-2)", count: 1 },
    ]);
    // the free model does not drag the price axis to zero
    expect(l.priceDomain).toEqual([10, 100]);
    expect(l.contextDomain).toEqual([100_000, 1_000_000]);
  });
});

describe("provider labels", () => {
  it("shows the host, the API family and a readable latency", () => {
    expect(providerHost("https://api.openai.com/v1")).toBe("api.openai.com");
    expect(providerHost("http://192.168.1.5:8125/v1")).toBe("192.168.1.5:8125");
    expect(providerHost("not a url")).toBe("not a url");
    expect(providerKindLabel("anthropic")).toBe("Anthropic Messages");
    expect(providerKindLabel("custom")).toBe("custom");
    expect(latencyLabel(212.4)).toBe("212 ms");
    expect(latencyLabel(1420)).toBe("1.4 s");
    expect(latencyLabel(Number.NaN)).toBe("—");
  });

  it("turns probe results into health", () => {
    expect(healthFromProbe({ ok: true, reason: "connected", latency_ms: 90 })).toEqual({ state: "ok", latencyMs: 90 });
    expect(healthFromProbe({ ok: false, reason: "auth_failed", latency_ms: 300, detail: "401" })).toEqual({
      state: "bad",
      reason: "auth_failed",
      latencyMs: 300,
      detail: "401",
    });
    expect(healthFromProbe(null)).toMatchObject({ state: "bad", reason: "provider_error" });
  });
});
