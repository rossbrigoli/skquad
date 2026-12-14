import { describe, expect, it } from "vitest";
import { ApiError } from "./api";
import {
  applyProviderMetadata,
  buildAIModelPayload,
  emptyAIModelForm,
  emptyPricingForm,
  filterModelOptions,
  formFromAIModel,
  formatCascadeReport,
  formatProviderGatewaySync,
  formatInUseMessage,
  formatMetadataResult,
  formatRate,
  grantedModelIds,
  grantDiff,
  groupModelsByProvider,
  inUseConflict,
  isDuplicateModel,
  isPlatformAdmin,
  modelFieldMode,
  modelRowFields,
  parseProviderModels,
  parseProviderModelMetadata,
  PRICING_RATE_KEYS,
  withForce,
  type AIModel,
  type AIModelFormValues,
  type CascadeReport,
  type ModelUsageEntry,
} from "./aimodels";

function form(overrides: Partial<AIModelFormValues> = {}): AIModelFormValues {
  return {
    ...emptyAIModelForm(),
    provider_id: "prov-1",
    model_name: "gpt-6-sol",
    display_name: "GPT-6 Sol",
    context_window: "200000",
    supports_tools: true,
    pricing: {
      input_per_1m: "2.5",
      cached_input_per_1m: "0.25",
      cache_write_per_1m: "3",
      output_per_1m: "15",
    },
    long_context_threshold_tokens: "272000",
    ...overrides,
  };
}

function model(overrides: Partial<AIModel> = {}): AIModel {
  return {
    id: "m1",
    provider_id: "prov-1",
    display_name: "GPT-6 Sol",
    model_name: "gpt-6-sol",
    context_window: 200000,
    supports_tools: true,
    supports_vision: true,
    pricing: {
      input_per_1m: 2.5,
      cached_input_per_1m: 0.25,
      cache_write_per_1m: 3,
      output_per_1m: 15,
    },
    long_context_threshold_tokens: 272000,
    status: "active",
    ...overrides,
  };
}

describe("buildAIModelPayload", () => {
  it("produces the exact POST/PATCH contract shape with long_context_threshold_tokens at top level", () => {
    const payload = buildAIModelPayload(form());
    expect(payload).toEqual({
      provider_id: "prov-1",
      model_name: "gpt-6-sol",
      display_name: "GPT-6 Sol",
      context_window: 200000,
      supports_tools: true,
      supports_vision: false,
      thinking_levels: [],
      default_thinking_level: "",
      pricing: {
        input_per_1m: 2.5,
        cached_input_per_1m: 0.25,
        cache_write_per_1m: 3,
        output_per_1m: 15,
      },
      long_context_threshold_tokens: 272000,
    });
    // The critical contract point: the threshold is NOT inside pricing.
    expect(payload.pricing).not.toHaveProperty("long_context_threshold_tokens");
    // decodeJSON DisallowUnknownFields — no stray keys anywhere.
    expect(Object.keys(payload).sort((a, b) => a.localeCompare(b))).toEqual(
      ["context_window", "default_thinking_level", "display_name", "long_context_threshold_tokens", "model_name", "pricing", "provider_id", "supports_tools", "supports_vision", "thinking_levels"],
    );
    expect(Object.keys(payload.pricing as object).sort((a, b) => a.localeCompare(b))).toEqual(
      [...PRICING_RATE_KEYS].sort((a, b) => a.localeCompare(b)),
    );
  });

  it("omits display_name when blank so the backend default (= model_name) applies", () => {
    const payload = buildAIModelPayload(form({ display_name: "   " }));
    expect(payload).not.toHaveProperty("display_name");
  });

  it("omits long_context_threshold_tokens when blank (PATCH: leave unchanged)", () => {
    const payload = buildAIModelPayload(form({ long_context_threshold_tokens: "" }));
    expect(payload).not.toHaveProperty("long_context_threshold_tokens");
  });

  it("names the offending rate when a pricing field is missing", () => {
    const bad = form();
    delete (bad.pricing as Record<string, string>).cached_input_per_1m;
    expect(() => buildAIModelPayload(bad)).toThrow(/cached_input_per_1m is required in pricing/);
  });

  it("names the offending rate when it is non-numeric or negative", () => {
    expect(() => buildAIModelPayload(form({ pricing: { ...form().pricing, output_per_1m: "free" } }))).toThrow(
      /output_per_1m in pricing must be numeric/,
    );
    expect(() => buildAIModelPayload(form({ pricing: { ...form().pricing, input_per_1m: "-1" } }))).toThrow(
      /input_per_1m in pricing must be non-negative/,
    );
  });

  it("rejects missing provider/model and bad context_window with field-named errors", () => {
    expect(() => buildAIModelPayload(form({ provider_id: " " }))).toThrow(/provider_id is required/);
    expect(() => buildAIModelPayload(form({ model_name: "" }))).toThrow(/model_name is required/);
    expect(() => buildAIModelPayload(form({ context_window: "lots" }))).toThrow(/context_window must be a non-negative integer/);
    expect(() => buildAIModelPayload(form({ long_context_threshold_tokens: "-5" }))).toThrow(
      /long_context_threshold_tokens must be a non-negative integer/,
    );
  });

  it("round-trips through formFromAIModel without changing the payload", () => {
    const original = model();
    const payload = buildAIModelPayload(formFromAIModel(original));
    expect(payload).toEqual({
      provider_id: "prov-1",
      model_name: "gpt-6-sol",
      display_name: "GPT-6 Sol",
      context_window: 200000,
      supports_tools: true,
      supports_vision: true,
      thinking_levels: [],
      default_thinking_level: "",
      pricing: { input_per_1m: 2.5, cached_input_per_1m: 0.25, cache_write_per_1m: 3, output_per_1m: 15 },
      long_context_threshold_tokens: 272000,
    });
  });
});

describe("error classification", () => {
  const usage: ModelUsageEntry[] = [
    { user_id: "u1", user_email: "alice@example.com", agent_id: "a1", agent_name: "alpha", squad_id: "s1", slot: "primary" },
    { user_id: "u2", user_email: "bob@example.com", agent_id: "", agent_name: "", squad_id: "", slot: "" },
  ];

  it("detects the S-103-shaped 409 in_use and returns the usage list", () => {
    const err = new ApiError(409, "in use", { error: "in_use", message: "in use", usage });
    expect(inUseConflict(err)).toEqual(usage);
  });

  it("returns null for a missing usage array but keeps the empty conflict", () => {
    const err = new ApiError(409, "in use", { error: "in_use" });
    expect(inUseConflict(err)).toEqual([]);
  });

  it("does not confuse duplicate_model with in_use", () => {
    const dup = new ApiError(409, "exists", { error: { code: "duplicate_model", message: "exists" } });
    expect(inUseConflict(dup)).toBeNull();
    expect(isDuplicateModel(dup)).toBe(true);
    expect(isDuplicateModel(new ApiError(409, "x", { error: "in_use" }))).toBe(false);
  });

  it("ignores non-409 and non-ApiError values", () => {
    expect(inUseConflict(new ApiError(500, "boom", { error: "in_use" }))).toBeNull();
    expect(inUseConflict(new Error("nope"))).toBeNull();
    expect(isDuplicateModel("nope")).toBe(false);
  });

  it("withForce appends ?force=true exactly once, merging with existing query params", () => {
    expect(withForce("/ai-models/m1", false)).toBe("/ai-models/m1");
    expect(withForce("/ai-models/m1", true)).toBe("/ai-models/m1?force=true");
    expect(withForce("/users/u1/models?x=1", true)).toBe("/users/u1/models?x=1&force=true");
  });
});

describe("in-use dialog copy", () => {
  it("lists affected agents with their slot and owner email", () => {
    const msg = formatInUseMessage([
      { user_id: "u1", user_email: "alice@example.com", agent_id: "a1", agent_name: "alpha", squad_id: "s1", slot: "primary" },
      { user_id: "u1", user_email: "alice@example.com", agent_id: "a2", agent_name: "beta", squad_id: "s1", slot: "fallback" },
    ]);
    expect(msg).toContain("alpha (primary) — alice@example.com");
    expect(msg).toContain("beta (fallback) — alice@example.com");
    expect(msg).toContain("2 user(s)/agent(s)");
  });

  it("labels grant-only entries as grants", () => {
    const msg = formatInUseMessage([
      { user_id: "u2", user_email: "bob@example.com", agent_id: "", agent_name: "", squad_id: "", slot: "" },
    ]);
    expect(msg).toContain("bob@example.com (grant)");
  });
});

describe("deprecate 200 report", () => {
  it("summarises affected agents and users", () => {
    const report: CascadeReport = {
      model_id: "m1",
      operation: "deprecate",
      affected_agents: 3,
      affected_users: ["u1", "u2"],
      key_actions: [
        { agent_id: "a1", agent_name: "alpha", squad_id: "s1", action: "updated" },
        { agent_id: "a2", agent_name: "beta", squad_id: "s1", action: "revoked" },
        { agent_id: "a3", agent_name: "gamma", squad_id: "s2", action: "updated" },
      ],
      failures: [],
    };
    const msg = formatCascadeReport(report);
    expect(msg).toContain("3 agent(s)");
    expect(msg).toContain("2 user(s)");
    expect(msg).toContain("3 virtual key(s) converged");
    expect(msg).not.toContain("WARNING");
  });

  it("surfaces convergence failures loudly", () => {
    const report: CascadeReport = {
      model_id: "m1",
      operation: "deprecate",
      affected_agents: 1,
      affected_users: ["u1"],
      key_actions: [],
      failures: [{ agent_id: "a1", agent_name: "alpha", squad_id: "s1", stage: "converge", error: "gateway down" }],
    };
    const msg = formatCascadeReport(report);
    expect(msg).toContain("WARNING");
    expect(msg).toContain("1 key convergence failure(s)");
  });

  it("mentions a gateway deployment that was kept (S-437)", () => {
    const report: CascadeReport = {
      model_id: "m1",
      operation: "deprecate",
      affected_agents: 0,
      affected_users: [],
      key_actions: [],
      failures: [],
      gateway_deployment: "kept: could not remove deployment dep-1: gateway down; the next model reconcile removes it",
    };
    const msg = formatCascadeReport(report);
    expect(msg).toContain(
      "WARNING: the model's gateway deployment was left in place: could not remove deployment dep-1: gateway down; the next model reconcile removes it.",
    );
  });

  it("says nothing extra when the deployment was removed or there was none", () => {
    for (const outcome of ["removed", "none", undefined]) {
      const msg = formatCascadeReport({
        model_id: "m1",
        operation: "deprecate",
        affected_agents: 0,
        affected_users: [],
        key_actions: [],
        failures: [],
        gateway_deployment: outcome,
      });
      expect(msg).toBe("deprecate: 0 agent(s) and 0 user(s) affected — 0 virtual key(s) converged.");
    }
  });
});

describe("AI Models list rendering", () => {
  it("renders every field including all four pricing rates", () => {
    const row = modelRowFields(model(), "openai-prod");
    expect(row.title).toBe("GPT-6 Sol");
    expect(row.subtitle).toBe("gpt-6-sol · openai-prod");
    expect(row.contextWindow).toBe("200,000 tokens");
    expect(row.tools).toBe("tools ✓");
    expect(row.rates.map((r) => r.label)).toEqual(["Input", "Cached input", "Cache write", "Output"]);
    expect(row.rates.map((r) => r.value)).toEqual(["$2.50/1M", "$0.25/1M", "$3.00/1M", "$15.00/1M"]);
    expect(row.longContextThreshold).toBe("long-context > 272,000 tokens");
    expect(row.status).toBe("active");
  });

  it("shows placeholders for missing capability/pricing data", () => {
    const row = modelRowFields(
      model({ supports_tools: false, context_window: 0, pricing: null, long_context_threshold_tokens: 0 }),
    );
    expect(row.tools).toBe("no tools");
    expect(row.contextWindow).toBe("unknown");
    expect(row.rates.every((r) => r.value === "—")).toBe(true);
    expect(row.longContextThreshold).toBe("no long-context tier");
    expect(row.subtitle).toContain("unknown provider");
  });

  it("formatRate handles zero, fractions and junk", () => {
    expect(formatRate(0)).toBe("$0.00/1M");
    expect(formatRate(0.000123)).toBe("$0.000123/1M");
    expect(formatRate("nope")).toBe("—");
    expect(formatRate(null)).toBe("—");
  });
});

describe("grant editor helpers", () => {
  it("grantedModelIds extracts ids", () => {
    expect(grantedModelIds([model({ id: "m1" }), model({ id: "m2" })])).toEqual(["m1", "m2"]);
  });

  it("grantDiff computes added and removed sets", () => {
    expect(grantDiff(["a", "b", "c"], ["b", "d"])).toEqual({ added: ["d"], removed: ["a", "c"] });
    expect(grantDiff(["a"], ["a"])).toEqual({ added: [], removed: [] });
  });
});

describe("role gating", () => {
  it("only platform_admin sees the admin tabs", () => {
    expect(isPlatformAdmin("platform_admin")).toBe(true);
    expect(isPlatformAdmin("user")).toBe(false);
    expect(isPlatformAdmin("")).toBe(false);
    expect(isPlatformAdmin()).toBe(false);
    expect(isPlatformAdmin(null)).toBe(false);
  });
});

// S-128 — grouping for the merged AI Models hierarchy tab
// (providers as groups, models nested underneath).
function provider(id: string, name = id) {
  return { id, name, kind: "openai", base_url: `https://${id}.test`, status: "active" };
}

function nestedModel(id: string, providerId: string, name = id): AIModel {
  return {
    id,
    provider_id: providerId,
    display_name: name,
    model_name: name,
    context_window: 200000,
    supports_tools: true,
    supports_vision: false,
    pricing: { input_per_1m: 1, cached_input_per_1m: 0.1, cache_write_per_1m: 1.25, output_per_1m: 2 },
    long_context_threshold_tokens: 0,
    status: "active",
  };
}

describe("groupModelsByProvider (S-128)", () => {
  it("nests models under their provider in provider-list order", () => {
    const providers = [provider("p-1"), provider("p-2")];
    const models = [nestedModel("m-2", "p-2"), nestedModel("m-1a", "p-1"), nestedModel("m-1b", "p-1")];
    const { groups, orphans } = groupModelsByProvider(providers, models);
    expect(orphans).toEqual([]);
    expect(groups.map((g) => g.provider.id)).toEqual(["p-1", "p-2"]);
    expect(groups[0].models.map((m) => m.id)).toEqual(["m-1a", "m-1b"]);
    expect(groups[1].models.map((m) => m.id)).toEqual(["m-2"]);
  });

  it("keeps providers with no models as empty groups", () => {
    const { groups, orphans } = groupModelsByProvider([provider("p-empty")], []);
    expect(groups).toHaveLength(1);
    expect(groups[0].models).toEqual([]);
    expect(orphans).toEqual([]);
  });

  it("returns models with unknown/missing providers as orphans", () => {
    const models = [nestedModel("m-ghost", "p-gone"), nestedModel("m-ok", "p-1")];
    const { groups, orphans } = groupModelsByProvider([provider("p-1")], models);
    expect(groups[0].models.map((m) => m.id)).toEqual(["m-ok"]);
    expect(orphans.map((m) => m.id)).toEqual(["m-ghost"]);
  });

  it("handles empty provider list (everything orphaned)", () => {
    const { groups, orphans } = groupModelsByProvider([], [nestedModel("m-1", "p-x")]);
    expect(groups).toEqual([]);
    expect(orphans.map((m) => m.id)).toEqual(["m-1"]);
  });
});

// S-125 — provider model dropdown helpers.
describe("parseProviderModels", () => {
  it("extracts a clean, deduped model list", () => {
    expect(
      parseProviderModels({
        provider_id: "p1",
        models: ["gpt-4o", " gpt-4o-mini ", "gpt-4o", "", 42, null],
      }),
    ).toEqual(["gpt-4o", "gpt-4o-mini"]);
  });

  it("degrades to [] on malformed payloads", () => {
    expect(parseProviderModels(null)).toEqual([]);
    expect(parseProviderModels(undefined)).toEqual([]);
    expect(parseProviderModels({})).toEqual([]);
    expect(parseProviderModels({ models: "nope" })).toEqual([]);
  });
});

describe("filterModelOptions", () => {
  const models = ["claude-sonnet-4", "gpt-4o", "gpt-4o-mini", "llama3"];

  it("returns everything for an empty query", () => {
    expect(filterModelOptions(models, "")).toEqual(models);
    expect(filterModelOptions(models, "   ")).toEqual(models);
  });

  it("filters case-insensitively by substring", () => {
    expect(filterModelOptions(models, "GPT")).toEqual(["gpt-4o", "gpt-4o-mini"]);
    expect(filterModelOptions(models, "mini")).toEqual(["gpt-4o-mini"]);
    expect(filterModelOptions(models, "nothing-matches")).toEqual([]);
  });
});

describe("modelFieldMode", () => {
  it("disables the field until a provider is selected", () => {
    expect(modelFieldMode(false, false, "")).toBe("none");
    expect(modelFieldMode(false, true, "x")).toBe("none");
  });

  it("prioritises loading over error", () => {
    expect(modelFieldMode(true, true, "stale error")).toBe("loading");
  });

  it("falls back to free text when the fetch failed", () => {
    expect(modelFieldMode(true, false, "boom")).toBe("fallback");
  });

  it("shows the dropdown on success", () => {
    expect(modelFieldMode(true, false, "")).toBe("dropdown");
  });
});

// --- S-208: context window validation + provider metadata prefill ---

describe("context_window validation (S-208)", () => {
  it("accepts a sane positive integer", () => {
    expect(buildAIModelPayload(form({ context_window: "128000" })).context_window).toBe(128000);
  });

  it("rejects values above MAX_CONTEXT_WINDOW", () => {
    expect(() => buildAIModelPayload(form({ context_window: "10000001" }))).toThrow(/at most/);
    expect(() => buildAIModelPayload(form({ context_window: "999999999" }))).toThrow(/at most/);
  });

  it("rejects negative and non-integer values", () => {
    expect(() => buildAIModelPayload(form({ context_window: "-1" }))).toThrow(/non-negative/);
    expect(() => buildAIModelPayload(form({ context_window: "1.5" }))).toThrow(/non-negative integer/);
  });

  it("empty context_window means unknown (0)", () => {
    expect(buildAIModelPayload(form({ context_window: "" })).context_window).toBe(0);
  });
});

describe("parseProviderModelMetadata (S-208)", () => {
  it("parses OpenRouter-style metadata", () => {
    const meta = parseProviderModelMetadata({
      context_window: 128000,
      pricing: { input_per_1m: 2.5, output_per_1m: 10 },
      source: "openai-compatible models API",
    });
    expect(meta.contextWindow).toBe(128000);
    expect(meta.pricing.input_per_1m).toBe(2.5);
    expect(meta.pricing.output_per_1m).toBe(10);
    expect(meta.found).toBe(true);
  });

  it("treats zero/absent values as not found", () => {
    expect(parseProviderModelMetadata({ context_window: 0 }).found).toBe(false);
    expect(parseProviderModelMetadata({}).found).toBe(false);
    expect(parseProviderModelMetadata(null).found).toBe(false);
    expect(parseProviderModelMetadata("garbage").found).toBe(false);
  });

  it("drops out-of-range and non-numeric values", () => {
    const meta = parseProviderModelMetadata({
      context_window: 99_999_999_999,
      pricing: { input_per_1m: -1, output_per_1m: "ten", cache_write_per_1m: 3 },
    });
    expect(meta.contextWindow).toBe(0);
    expect(meta.pricing.input_per_1m).toBeUndefined();
    expect(meta.pricing.output_per_1m).toBeUndefined();
    expect(meta.pricing.cache_write_per_1m).toBe(3);
  });
});

describe("applyProviderMetadata (S-208)", () => {
  const meta = parseProviderModelMetadata({
    context_window: 200000,
    pricing: { input_per_1m: 2.5, output_per_1m: 10 },
  });

  it("fills only empty fields", () => {
    const empty = { ...emptyAIModelForm(), provider_id: "p", model_name: "m" };
    const r = applyProviderMetadata(empty, meta);
    expect(r.values.context_window).toBe("200000");
    expect(r.values.pricing.input_per_1m).toBe("2.5");
    expect(r.values.pricing.output_per_1m).toBe("10");
    expect(r.filled).toContain("Context window");
    expect(r.unavailable).toContain("Cached input");
  });

  it("never overwrites existing values", () => {
    const f = form({ context_window: "12345", pricing: { ...emptyPricingForm(), input_per_1m: "9" } });
    const r = applyProviderMetadata(f, meta);
    expect(r.values.context_window).toBe("12345");
    expect(r.values.pricing.input_per_1m).toBe("9");
    expect(r.kept).toContain("Context window");
    expect(r.kept).toContain("Input");
  });

  it("reports unavailable fields when provider has nothing", () => {
    const r = applyProviderMetadata(emptyAIModelForm(), parseProviderModelMetadata({}));
    expect(r.filled).toHaveLength(0);
    expect(r.unavailable).toContain("Context window");
    expect(formatMetadataResult(r)).toMatch(/Not available from provider/);
  });
});

describe("formatProviderGatewaySync (S-430)", () => {
  it("is empty when the save did not touch the gateway", () => {
    expect(formatProviderGatewaySync({ id: "p1" })).toBe("");
    expect(formatProviderGatewaySync(null)).toBe("");
    expect(formatProviderGatewaySync({ gateway_models: { updated: [], unchanged: ["a"], missing: [], failed: [] } })).toBe("");
  });

  it("confirms rewritten models", () => {
    const msg = formatProviderGatewaySync({ gateway_models: { updated: ["a", "b"], unchanged: [], missing: [], failed: [] } });
    expect(msg).toBe("Provider saved. 2 model(s) now use the new provider settings.");
  });

  it("warns about failed and missing models by name", () => {
    const msg = formatProviderGatewaySync({
      gateway_models: { updated: ["a"], missing: ["c"], failed: [{ model: "b", error: "boom" }] },
    });
    expect(msg).toContain("1 model(s) now use");
    expect(msg).toContain("WARNING: the gateway update did not complete for 1 model(s) (b)");
    expect(msg).toContain("not set up in the gateway (c)");
    expect(msg).toContain("Reconcile gateway models");
    expect(msg).not.toContain("boom");
  });

  it("warns once when the sync could not run", () => {
    const msg = formatProviderGatewaySync({
      gateway_models: { updated: [], failed: [], error: "could not list gateway model deployments: 500" },
    });
    expect(msg).toContain("the gateway could not be updated");
    expect(msg).toContain("Reconcile gateway models");
    expect(msg).not.toContain("500");
  });

  it("names ambiguous models and points to the reconcile (S-437)", () => {
    const msg = formatProviderGatewaySync({ gateway_models: { ambiguous: [{ model: "gpt-x", error: "2 deployments" }] } });
    expect(msg).toContain("cannot be told apart from another one with the same name (gpt-x)");
    expect(msg).toContain("Reconcile gateway models");
    expect(msg).not.toContain("2 deployments");
  });

  it("ignores entries without a model name", () => {
    expect(formatProviderGatewaySync({ gateway_models: { failed: [{ model: "", error: "x" }, null] } })).toBe("");
  });
});
