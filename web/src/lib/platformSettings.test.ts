import { afterEach, describe, expect, it, vi } from "vitest";

import * as api from "./api";
import { defaultAgentResources } from "./agentResources";
import {
  type PlatformSettingsCurrent,
  diffPlatformSettings,
  formatGatewayKeysResult,
  formatGatewayModelsResult,
  formFromPlatformSettings,
  hasPlatformSettingsChanges,
  loadPlatformSettings,
  normalizeEmbedderRuntime,
  reconcileGatewayKeys,
  reconcileGatewayModels,
  savePlatformSettingsChanges,
} from "./platformSettings";

// S-219 — the Platform tab's single Save sends ONLY the settings that
// actually changed. These tests lock the diff/validate/merge logic.

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    apiGet: vi.fn(),
    apiPut: vi.fn(),
    apiPost: vi.fn(),
  };
});

const CURRENT: PlatformSettingsCurrent = {
  idleMinutes: 15,
  embedderRuntime: "auto",
  agentResources: defaultAgentResources(),
};

describe("diffPlatformSettings", () => {
  it("produces no changes when the form matches current", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, formFromPlatformSettings(CURRENT));
    expect(errors).toEqual([]);
    expect(hasPlatformSettingsChanges(changes)).toBe(false);
  });

  it("includes only the idle minutes when only that changed", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      idleMinutes: "30",
    });
    expect(errors).toEqual([]);
    expect(changes).toEqual({ idle_scale_to_zero_minutes: 30 });
  });

  it("includes only the embedder runtime when only that changed", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      embedderRuntime: "cuda",
    });
    expect(errors).toEqual([]);
    expect(changes).toEqual({ embedder_runtime: "cuda" });
  });

  it("includes both keys when both changed", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      idleMinutes: "60",
      embedderRuntime: "cpu",
    });
    expect(errors).toEqual([]);
    expect(changes).toEqual({ idle_scale_to_zero_minutes: 60, embedder_runtime: "cpu" });
  });

  it("includes the agent resources block when a resource field changed (S-287)", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      agentResources: { ...CURRENT.agentResources, cpu_limit: "1" },
    });
    expect(errors).toEqual([]);
    expect(changes).toEqual({
      agent_resources: { ...CURRENT.agentResources, cpu_limit: "1" },
    });
  });

  it("reports invalid agent resources without emitting a change (S-287)", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      agentResources: { ...CURRENT.agentResources, cpu_request: "2", cpu_limit: "500m" },
    });
    expect(errors).toEqual(["CPU request must not exceed CPU limit."]);
    expect(hasPlatformSettingsChanges(changes)).toBe(false);
  });

  it("reports empty agent resource fields as errors (S-287)", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      agentResources: { ...CURRENT.agentResources, memory_limit: "  " },
    });
    expect(errors).toEqual(["Memory limit is required."]);
    expect(hasPlatformSettingsChanges(changes)).toBe(false);
  });

  it("reports invalid minutes without emitting a change", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      idleMinutes: "999",
    });
    expect(errors).toEqual(["Must be between 1 and 240 minutes."]);
    expect(hasPlatformSettingsChanges(changes)).toBe(false);
  });

  it("reports empty minutes as an error (no implicit fallback on save)", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      idleMinutes: "",
    });
    expect(errors).toEqual(["Enter a number of minutes."]);
    expect(hasPlatformSettingsChanges(changes)).toBe(false);
  });

  it("reports an unknown runtime without emitting a change", () => {
    const { changes, errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      embedderRuntime: "quantum" as PlatformSettingsCurrent["embedderRuntime"],
    });
    expect(errors).toHaveLength(1);
    expect(errors[0]).toMatch(/Must be one of/);
    expect(hasPlatformSettingsChanges(changes)).toBe(false);
  });

  it("accumulates errors from both fields", () => {
    const { errors } = diffPlatformSettings(CURRENT, {
      ...formFromPlatformSettings(CURRENT),
      idleMinutes: "0",
      embedderRuntime: "turbo" as PlatformSettingsCurrent["embedderRuntime"],
    });
    expect(errors).toHaveLength(2);
  });
});

describe("loadPlatformSettings", () => {
  afterEach(() => vi.clearAllMocks());

  it("reads both settings from one GET with defaults when unset", async () => {
    vi.mocked(api.apiGet).mockResolvedValueOnce({ idle_scale_to_zero_minutes: 20, embedder_runtime: "vulkan" });
    await expect(loadPlatformSettings("tok")).resolves.toEqual({
      idleMinutes: 20,
      embedderRuntime: "vulkan",
      agentResources: defaultAgentResources(),
    });
    expect(api.apiGet).toHaveBeenCalledTimes(1);
    expect(api.apiGet).toHaveBeenCalledWith("/admin/settings", "tok");
  });

  it("falls back to defaults for missing values", async () => {
    vi.mocked(api.apiGet).mockResolvedValueOnce({});
    await expect(loadPlatformSettings("tok")).resolves.toEqual({
      idleMinutes: 15,
      embedderRuntime: "auto",
      agentResources: defaultAgentResources(),
    });
  });

  it("reads the agent resources block when present (S-287)", async () => {
    vi.mocked(api.apiGet).mockResolvedValueOnce({
      agent_resources: { cpu_request: "250m", cpu_limit: "1", memory_request: "256Mi", memory_limit: "1Gi" },
    });
    const loaded = await loadPlatformSettings("tok");
    expect(loaded.agentResources).toEqual({
      cpu_request: "250m",
      cpu_limit: "1",
      memory_request: "256Mi",
      memory_limit: "1Gi",
    });
  });
});

describe("savePlatformSettingsChanges", () => {
  afterEach(() => vi.clearAllMocks());

  it("sends ONE PUT containing only the changed keys", async () => {
    vi.mocked(api.apiPut).mockResolvedValueOnce({ idle_scale_to_zero_minutes: 45 });
    const updated = await savePlatformSettingsChanges("tok", CURRENT, { idle_scale_to_zero_minutes: 45 });
    expect(api.apiPut).toHaveBeenCalledTimes(1);
    expect(api.apiPut).toHaveBeenCalledWith("/admin/settings", "tok", { idle_scale_to_zero_minutes: 45 });
    // Untouched settings survive the merge; changed ones update.
    expect(updated).toEqual({ idleMinutes: 45, embedderRuntime: "auto", agentResources: defaultAgentResources() });
  });

  it("merges a runtime-only change without clobbering minutes", async () => {
    vi.mocked(api.apiPut).mockResolvedValueOnce({ embedder_runtime: "cuda" });
    const updated = await savePlatformSettingsChanges("tok", CURRENT, { embedder_runtime: "cuda" });
    expect(api.apiPut).toHaveBeenCalledWith("/admin/settings", "tok", { embedder_runtime: "cuda" });
    expect(updated).toEqual({ idleMinutes: 15, embedderRuntime: "cuda", agentResources: defaultAgentResources() });
  });

  it("merges an agent-resources-only change without clobbering the rest (S-287)", async () => {
    const newResources = { ...CURRENT.agentResources, memory_limit: "1Gi" };
    vi.mocked(api.apiPut).mockResolvedValueOnce({ agent_resources: newResources });
    const updated = await savePlatformSettingsChanges("tok", CURRENT, { agent_resources: newResources });
    expect(api.apiPut).toHaveBeenCalledWith("/admin/settings", "tok", { agent_resources: newResources });
    expect(updated).toEqual({
      idleMinutes: 15,
      embedderRuntime: "auto",
      agentResources: newResources,
    });
  });

  it("refuses to PUT an empty change set", async () => {
    await expect(savePlatformSettingsChanges("tok", CURRENT, {})).rejects.toThrow(/Nothing to save/);
    expect(api.apiPut).not.toHaveBeenCalled();
  });
});

describe("normalizeEmbedderRuntime", () => {
  it("lowercases known values and defaults unknown/missing", () => {
    expect(normalizeEmbedderRuntime("CUDA")).toBe("cuda");
    expect(normalizeEmbedderRuntime("bogus")).toBe("auto");
    expect(normalizeEmbedderRuntime(undefined)).toBe("auto");
  });
});

// S-351: gateway reconcile wrappers + summary formatters.
describe("gateway reconcile wrappers", () => {
  it("reconcileGatewayKeys POSTs the admin endpoint with the token", async () => {
    vi.mocked(api.apiPost).mockResolvedValueOnce({ checked: 2 });
    await expect(reconcileGatewayKeys("tok")).resolves.toEqual({ checked: 2 });
    expect(api.apiPost).toHaveBeenCalledWith("/admin/gateway/keys/reconcile", "tok", {});
  });

  it("reconcileGatewayModels POSTs the admin endpoint with the token", async () => {
    vi.mocked(api.apiPost).mockResolvedValueOnce({ registered: ["m"] });
    await expect(reconcileGatewayModels("tok")).resolves.toEqual({ registered: ["m"] });
    expect(api.apiPost).toHaveBeenCalledWith("/admin/gateway/models/reconcile", "tok", {});
  });
});

describe("formatGatewayKeysResult", () => {
  it("summarises the action counts", () => {
    expect(
      formatGatewayKeysResult({ checked: 4, provisioned: 1, updated: 2, revoked: 0, adopted: 0, none: 1, errors: 0 }),
    ).toBe("Gateway keys: checked 4 agent(s) — 1 provisioned, 2 updated, 0 revoked, 0 adopted, 1 unchanged.");
  });

  it("appends per-agent failures when present", () => {
    const text = formatGatewayKeysResult({
      checked: 2,
      errors: 1,
      failures: [{ agent_id: "agent-9", error: "gateway 502" }],
    });
    expect(text).toContain("1 failure(s): agent-9: gateway 502");
  });

  it("caps the failure list with a (+N more) tail", () => {
    const failures = Array.from({ length: 5 }, (_, i) => ({ agent_id: `a${i}`, error: "e" }));
    expect(formatGatewayKeysResult({ checked: 5, failures })).toContain("5 failure(s): a0: e; a1: e; a2: e (+2 more)");
  });

  it("tolerates a missing body", () => {
    expect(formatGatewayKeysResult({})).toBe("Gateway keys: checked 0 agent(s) — 0 provisioned, 0 updated, 0 revoked, 0 adopted, 0 unchanged.");
  });
});

describe("formatGatewayModelsResult", () => {
  it("summarises registered/re-keyed/already-present", () => {
    expect(
      formatGatewayModelsResult({ registered: ["llama"], rekeyed: [], already_present: ["gpt", "mixtral"], failed: [], extras: [] }),
    ).toBe("Gateway models: 1 registered, 0 re-keyed, 2 already present.");
  });

  it("appends failures and extras when present", () => {
    const text = formatGatewayModelsResult({
      registered: [],
      rekeyed: ["a"],
      already_present: [],
      failed: [{ model: "b", error: "no provider" }],
      extras: [{ model_name: "ghost", deployment_id: "d1" }],
    });
    expect(text).toContain("1 failure(s): b: no provider");
    expect(text).toContain("1 extra gateway deployment(s) left as-is: ghost.");
  });

  it("lists stale deployments the reconcile removed (S-437)", () => {
    const text = formatGatewayModelsResult({
      registered: [],
      rekeyed: [],
      already_present: ["gpt"],
      removed: [{ model_name: "gpt", deployment_id: "d-old" }, { deployment_id: "d-x" }],
    });
    expect(text).toBe(
      "Gateway models: 0 registered, 0 re-keyed, 1 already present. Removed 2 stale gateway deployment(s): gpt, d-x.",
    );
  });

  it("tolerates a missing body", () => {
    expect(formatGatewayModelsResult({})).toBe("Gateway models: 0 registered, 0 re-keyed, 0 already present.");
  });
});
