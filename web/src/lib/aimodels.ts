// WP6 (S-111) — AI Models admin UI logic layer (ADR-0010).
//
// Browser-independent helpers for the Settings → AI Models / Access tabs:
// payload building against the control-plane contract, error classification
// (409 in_use vs duplicate_model), and display formatting. Kept out of the
// React components so the contract shape is unit-testable in the node
// environment, matching this repo's "logic layer" test philosophy.

import { ApiError, type AIProvider } from "./api";
import { asThinkingLevel, modelThinkingLevels } from "./thinking";

// --- Types mirroring control-plane JSON (domain.AIModel, model_cascade.go) ---

export const PRICING_RATE_KEYS = [
  "input_per_1m",
  "cached_input_per_1m",
  "cache_write_per_1m",
  "output_per_1m",
] as const;

export type PricingRateKey = (typeof PRICING_RATE_KEYS)[number];

export const PRICING_RATE_LABELS: Record<PricingRateKey, string> = {
  input_per_1m: "Input",
  cached_input_per_1m: "Cached input",
  cache_write_per_1m: "Cache write",
  output_per_1m: "Output",
};

export type AIModelPricing = Record<PricingRateKey, number>;

export type AIModel = {
  id: string;
  provider_id: string;
  display_name: string;
  model_name: string;
  context_window: number;
  supports_tools: boolean;
  supports_vision: boolean;
  // S-438: reasoning_effort values this model accepts; absent/empty =
  // the model has no thinking knob (never send reasoning_effort to it).
  // Values are model-defined tokens (0082): GPT-6.1 Sol adds xhigh/max.
  thinking_levels?: string[] | null;
  // 0082: which thinking_levels entry is this model's default effort.
  default_thinking_level?: string | null;
  pricing: Partial<AIModelPricing> | null;
  long_context_threshold_tokens: number;
  status: string;
  registered_by?: string;
  created_at?: string;
  updated_at?: string;
};

// One holder of a live reference to an AI Model: a user grant (no agent)
// or an agent binding with the slot ("primary"/"fallback") named.
export type ModelUsageEntry = {
  user_id: string;
  user_email: string;
  agent_id: string;
  agent_name: string;
  squad_id: string;
  slot: string;
};

export type CascadeKeyAction = {
  agent_id: string;
  agent_name: string;
  squad_id: string;
  action: string;
};

export type CascadeFailure = {
  agent_id: string;
  agent_name: string;
  squad_id: string;
  stage: string;
  error: string;
};

// 200 report from POST /ai-models/{id}/deprecate (NOT 204).
export type CascadeReport = {
  model_id: string;
  operation: string;
  affected_agents: number;
  affected_users: string[];
  key_actions: CascadeKeyAction[];
  failures: CascadeFailure[];
  // S-437 (deprecate): what happened to the model's own gateway
  // deployment: "removed", "none" or "kept: <reason>". Absent when the
  // gateway is not configured.
  gateway_deployment?: string;
};

export type AdminUser = {
  id: string;
  email: string;
  name: string;
  role: string;
};

// --- Role gating -------------------------------------------------------

export const PLATFORM_ADMIN_ROLE = "platform_admin";

// S-208: sanity ceiling for the context_window field. Values above this
// are typos or fabricated provider metadata, not real models; the
// control-plane enforces the same bound.
export const MAX_CONTEXT_WINDOW = 10_000_000;

export function isPlatformAdmin(role?: string | null): boolean {
  return (role ?? "") === PLATFORM_ADMIN_ROLE;
}

// --- Form state --------------------------------------------------------

export type AIModelFormValues = {
  provider_id: string;
  model_name: string;
  display_name: string;
  context_window: string;
  supports_tools: boolean;
  supports_vision: boolean;
  // S-438/0082: the admin-defined ordered list of effort tokens this
  // model accepts (empty = no thinking knob); default_thinking_level is
  // which entry the UI pre-selects for agents without an explicit level.
  thinking_levels: string[];
  default_thinking_level: string;
  pricing: Record<PricingRateKey, string>;
  long_context_threshold_tokens: string;
};

export function emptyPricingForm(): Record<PricingRateKey, string> {
  return {
    input_per_1m: "",
    cached_input_per_1m: "",
    cache_write_per_1m: "",
    output_per_1m: "",
  };
}

export function emptyAIModelForm(): AIModelFormValues {
  return {
    provider_id: "",
    model_name: "",
    display_name: "",
    context_window: "",
    supports_tools: true,
    supports_vision: false,
    // Safe default: no thinking knob until the admin declares it (S-438).
    thinking_levels: [],
    default_thinking_level: "",
    pricing: emptyPricingForm(),
    long_context_threshold_tokens: "",
  };
}

export function formFromAIModel(m: AIModel): AIModelFormValues {
  const pricing = emptyPricingForm();
  for (const key of PRICING_RATE_KEYS) {
    const raw = m.pricing?.[key];
    pricing[key] = raw === undefined || raw === null ? "" : String(raw);
  }
  return {
    provider_id: m.provider_id ?? "",
    model_name: m.model_name ?? "",
    display_name: m.display_name ?? "",
    context_window: m.context_window ? String(m.context_window) : "",
    supports_tools: !!m.supports_tools,
    supports_vision: !!m.supports_vision,
    thinking_levels: modelThinkingLevels(m),
    default_thinking_level: typeof m.default_thinking_level === "string" ? m.default_thinking_level : "",
    pricing,
    long_context_threshold_tokens: m.long_context_threshold_tokens
      ? String(m.long_context_threshold_tokens)
      : "",
  };
}

// normalizeThinkingLevelsForm cleans the registration form's level list:
// trimmed, lowercased, invalid tokens dropped, duplicates removed (order
// preserved). The API re-validates; this only keeps junk out of the wire.
export function normalizeThinkingLevelsForm(levels: string[]): string[] {
  const out: string[] = [];
  for (const entry of levels ?? []) {
    const v = asThinkingLevel(entry);
    if (v && !out.includes(v)) out.push(v);
  }
  return out.slice(0, 8);
}

function parseRate(key: PricingRateKey, raw: string): number {
  const trimmed = (raw ?? "").trim();
  if (trimmed === "") {
    throw new Error(`${key} is required in pricing`);
  }
  const value = Number(trimmed);
  if (!Number.isFinite(value)) {
    throw new Error(`${key} in pricing must be numeric`);
  }
  if (value < 0) {
    throw new Error(`${key} in pricing must be non-negative`);
  }
  return value;
}

function parseNonNegativeInt(field: string, raw: string, allowEmpty: boolean): number | undefined {
  const trimmed = (raw ?? "").trim();
  if (trimmed === "") {
    if (allowEmpty) return undefined;
    throw new Error(`${field} is required`);
  }
  const value = Number(trimmed);
  if (!Number.isInteger(value) || value < 0) {
    throw new Error(`${field} must be a non-negative integer`);
  }
  return value;
}

// buildAIModelPayload produces the exact POST/PATCH body the API accepts
// (decodeJSON DisallowUnknownFields — no extra keys). Critical contract
// points: `long_context_threshold_tokens` is TOP-LEVEL (not inside
// pricing), and pricing carries exactly the four per-1M rates.
// display_name is omitted when blank so the backend default (= model_name)
// applies; PATCH rejects an empty display_name outright.
export function buildAIModelPayload(v: AIModelFormValues): Record<string, unknown> {
  const providerId = (v.provider_id ?? "").trim();
  if (providerId === "") throw new Error("provider_id is required");
  const modelName = (v.model_name ?? "").trim();
  if (modelName === "") throw new Error("model_name is required");

  const contextWindow = parseNonNegativeInt("context_window", v.context_window, true) ?? 0;
  // S-208: bound the field so a typo can't poison compaction thresholds.
  if (contextWindow > MAX_CONTEXT_WINDOW) {
    throw new Error(`context_window must be at most ${MAX_CONTEXT_WINDOW}`);
  }

  const pricing: AIModelPricing = {
    input_per_1m: parseRate("input_per_1m", v.pricing.input_per_1m),
    cached_input_per_1m: parseRate("cached_input_per_1m", v.pricing.cached_input_per_1m),
    cache_write_per_1m: parseRate("cache_write_per_1m", v.pricing.cache_write_per_1m),
    output_per_1m: parseRate("output_per_1m", v.pricing.output_per_1m),
  };

  const payload: Record<string, unknown> = {
    provider_id: providerId,
    model_name: modelName,
    context_window: contextWindow,
    supports_tools: !!v.supports_tools,
    supports_vision: !!v.supports_vision,
    thinking_levels: normalizeThinkingLevelsForm(v.thinking_levels),
    default_thinking_level: normalizeThinkingLevelsForm([v.default_thinking_level ?? ""])[0] ?? "",
    pricing,
  };
  const displayName = (v.display_name ?? "").trim();
  if (displayName !== "") {
    payload.display_name = displayName;
  }
  const threshold = parseNonNegativeInt("long_context_threshold_tokens", v.long_context_threshold_tokens, true);
  if (threshold !== undefined) {
    payload.long_context_threshold_tokens = threshold;
  }
  return payload;
}

// --- Error classification ---------------------------------------------

// isInUseConflict detects the S-103-shaped 409 ({"error":"in_use",
// "usage":[...]}) shared by model delete and grant-set PUT removals.
export function inUseConflict(err: unknown): ModelUsageEntry[] | null {
  if (!(err instanceof ApiError) || err.status !== 409) return null;
  const body = err.body as { error?: unknown; usage?: unknown } | undefined;
  if (!body || body.error !== "in_use") return null;
  return Array.isArray(body.usage) ? (body.usage as ModelUsageEntry[]) : [];
}

export function isDuplicateModel(err: unknown): boolean {
  if (!(err instanceof ApiError) || err.status !== 409) return false;
  const body = err.body as { error?: unknown } | undefined;
  return !!body && typeof body.error === "object" && (body.error as { code?: string })?.code === "duplicate_model";
}

// withForce appends the ?force=true retry parameter exactly once.
export function withForce(path: string, force: boolean): string {
  if (!force) return path;
  return `${path}${path.includes("?") ? "&" : "?"}force=true`;
}

// --- Display formatting ------------------------------------------------

export function formatRate(raw: unknown): string {
  if (raw === null || raw === undefined || raw === "") return "—";
  const value = Number(raw);
  if (!Number.isFinite(value) || value < 0) return "—";
  return `$${value.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 6 })}/1M`;
}

export type AIModelRow = {
  title: string;
  subtitle: string;
  contextWindow: string;
  tools: string;
  vision: string;
  // S-438: "thinking: low/medium/high" or "no thinking".
  thinking: string;
  rates: { key: PricingRateKey; label: string; value: string }[];
  longContextThreshold: string;
  status: string;
};

// S-128 — hierarchy grouping for the merged Settings → AI Models tab:
// providers are credential-holder groups, models nest underneath.
export type ProviderModelGroup = {
  provider: AIProvider;
  models: AIModel[];
};

// groupModelsByProvider orders groups by the providers list and keeps
// each bucket in the models list order. Models whose provider is missing
// (data drift — the FK should prevent this, but the UI must not hide
// them) come back as `orphans` for a separate "Unassigned" section.
export function groupModelsByProvider(
  providers: AIProvider[],
  models: AIModel[],
): { groups: ProviderModelGroup[]; orphans: AIModel[] } {
  const providerIds = new Set(providers.map((p) => p.id));
  const bucketed = new Map<string, AIModel[]>();
  const orphans: AIModel[] = [];
  for (const m of models) {
    if (!providerIds.has(m.provider_id)) {
      orphans.push(m);
      continue;
    }
    const bucket = bucketed.get(m.provider_id);
    if (bucket) bucket.push(m);
    else bucketed.set(m.provider_id, [m]);
  }
  const groups = providers.map((provider) => ({ provider, models: bucketed.get(provider.id) ?? [] }));
  return { groups, orphans };
}

// thinkingBadge renders the model row's thinking capability cell
// (S-438/0082). Extracted from modelRowFields: the inline form nested a
// ternary inside a template literal (Sonar S3358/S4624).
function thinkingBadge(m: AIModel): string {
  const levels = m.thinking_levels ?? [];
  if (levels.length === 0) return "no thinking";
  const def = m.default_thinking_level ? ` (default ${m.default_thinking_level})` : "";
  return `thinking: ${levels.join("/")}${def}`;
}

// modelRowFields is the single source of truth for what the AI Models
// list row renders — every contract field, including all four rates.
export function modelRowFields(m: AIModel, providerName?: string): AIModelRow {
  return {
    title: m.display_name || m.model_name,
    subtitle: `${m.model_name} · ${providerName ?? "unknown provider"}`,
    contextWindow:
      m.context_window > 0 ? `${m.context_window.toLocaleString("en-US")} tokens` : "unknown",
    tools: m.supports_tools ? "tools ✓" : "no tools",
    vision: m.supports_vision ? "vision ✓" : "no vision",
    thinking: thinkingBadge(m),
    rates: PRICING_RATE_KEYS.map((key) => ({
      key,
      label: PRICING_RATE_LABELS[key],
      value: formatRate(m.pricing?.[key]),
    })),
    longContextThreshold:
      m.long_context_threshold_tokens > 0
        ? `long-context > ${m.long_context_threshold_tokens.toLocaleString("en-US")} tokens`
        : "no long-context tier",
    status: m.status || "unknown",
  };
}

// formatInUseMessage renders the ConfirmDialog body for a 409 in_use:
// affected users and agents, with the binding slot shown.
export function formatInUseMessage(usage: ModelUsageEntry[]): string {
  if (usage.length === 0) {
    return "This is still referenced. Continuing will force the change and converge any virtual keys.";
  }
  const parts = usage.map((u) => {
    if (u.agent_id) {
      const slot = u.slot ? ` (${u.slot})` : "";
      const owner = u.user_email ? ` — ${u.user_email}` : "";
      return `${u.agent_name || "unnamed agent"}${slot}${owner}`;
    }
    return `${u.user_email || "a user"} (grant)`;
  });
  return `Still referenced by ${usage.length} user(s)/agent(s): ${parts.join("; ")}. Continuing will revoke the grants, unbind those agents and converge their virtual keys.`;
}

// formatCascadeReport summarises the deprecate/force 200 report so the
// admin sees the blast radius (affected agents/users) up front.
export function formatCascadeReport(report: CascadeReport): string {
  const op = report.operation || "change";
  const users = Array.isArray(report.affected_users) ? report.affected_users.length : 0;
  const agents = report.affected_agents ?? 0;
  const keys = Array.isArray(report.key_actions) ? report.key_actions.length : 0;
  const failures = Array.isArray(report.failures) ? report.failures.length : 0;
  const tail =
    failures > 0
      ? ` — WARNING: ${failures} key convergence failure(s); retry or run the gateway key reconcile.`
      : ` — ${keys} virtual key(s) converged.`;
  return `${op}: ${agents} agent(s) and ${users} user(s) affected${tail}${gatewayDeploymentNote(report.gateway_deployment)}`;
}

// gatewayDeploymentNote adds a line only when the model's gateway
// deployment could not be removed: "removed" and "none" need no mention.
// The server's reason says what happens to it next.
function gatewayDeploymentNote(outcome: string | undefined): string {
  if (!outcome?.startsWith("kept")) return "";
  const reason = outcome.replace(/^kept:\s*/, "");
  return ` WARNING: the model's gateway deployment was left in place: ${reason}.`;
}

// S-430: a provider PATCH that changed the key, base URL or kind also
// rewrites the provider's gateway deployments and reports the outcome in
// gateway_models. formatProviderGatewaySync turns it into the note shown
// after the save; "" when the save did not touch the gateway or nothing
// needed saying.
export type ProviderGatewaySync = {
  updated?: string[];
  unchanged?: string[];
  missing?: string[];
  failed?: { model: string; error: string }[];
  ambiguous?: { model: string; error: string }[];
  error?: string;
};

const RECONCILE_HINT = 'run "Reconcile gateway models" under Platform';

function modelNames(list: unknown): string[] {
  if (!Array.isArray(list)) return [];
  return list
    .map((v) => (typeof v === "string" ? v : (v as { model?: unknown } | null)?.model))
    .filter((v): v is string => typeof v === "string" && v !== "");
}

export function formatProviderGatewaySync(body: unknown): string {
  const sync = (body as { gateway_models?: ProviderGatewaySync } | null)?.gateway_models;
  if (!sync || typeof sync !== "object") return "";
  if (typeof sync.error === "string" && sync.error !== "") {
    return `Provider saved. WARNING: the gateway could not be updated, so its models may still use the old settings; ${RECONCILE_HINT}.`;
  }
  const updated = modelNames(sync.updated);
  const failed = modelNames(sync.failed);
  const missing = modelNames(sync.missing);
  const ambiguous = modelNames(sync.ambiguous);
  const parts: string[] = [];
  if (updated.length > 0) {
    parts.push(`${updated.length} model(s) now use the new provider settings.`);
  }
  if (failed.length > 0) {
    parts.push(
      `WARNING: the gateway update did not complete for ${failed.length} model(s) (${failed.join(", ")}); ${RECONCILE_HINT}.`,
    );
  }
  if (missing.length > 0) {
    parts.push(`${missing.length} model(s) are not set up in the gateway (${missing.join(", ")}); ${RECONCILE_HINT}.`);
  }
  if (ambiguous.length > 0) {
    parts.push(
      `WARNING: ${ambiguous.length} model(s) were not changed because their gateway entry cannot be told apart from another one with the same name (${ambiguous.join(", ")}); ${RECONCILE_HINT}, which gives each model an entry of its own.`,
    );
  }
  return parts.length > 0 ? `Provider saved. ${parts.join(" ")}` : "";
}

// --- S-125: provider model dropdown helpers -------------------------

export type ProviderModelList = {
  provider_id: string;
  models: string[];
};

// parseProviderModels defensively extracts the model-name list from the
// control-plane passthrough (GET /registry/ai-providers/{id}/models).
// Anything malformed degrades to an empty list — the UI then shows the
// free-text fallback rather than a broken dropdown.
export function parseProviderModels(body: unknown): string[] {
  const raw = (body as ProviderModelList | null)?.models;
  if (!Array.isArray(raw)) return [];
  const out: string[] = [];
  const seen = new Set<string>();
  for (const item of raw) {
    if (typeof item !== "string") continue;
    const trimmed = item.trim();
    if (trimmed === "" || seen.has(trimmed)) continue;
    seen.add(trimmed);
    out.push(trimmed);
  }
  return out;
}

// filterModelOptions is the combobox filter: case-insensitive substring
// match; empty query returns the full list.
export function filterModelOptions(models: string[], query: string): string[] {
  const q = (query ?? "").trim().toLowerCase();
  if (q === "") return models;
  return models.filter((m) => m.toLowerCase().includes(q));
}

// modelFieldMode drives the model-name control in the register/edit
// dialog: no provider yet → disabled; fetch in flight → loading;
// fetch failed → free-text fallback; otherwise → dropdown.
export type ModelFieldMode = "none" | "loading" | "fallback" | "dropdown";

export function modelFieldMode(providerSelected: boolean, loading: boolean, error: string): ModelFieldMode {
  if (!providerSelected) return "none";
  if (loading) return "loading";
  if (error !== "") return "fallback";
  return "dropdown";
}

// --- S-208: provider model metadata prefill --------------------------

// ProviderModelMetadata is the normalised "Fetch from provider" result
// (GET /registry/ai-providers/{id}/model-metadata). Zero/absent
// fields mean the provider did not expose the value — the UI shows a
// "not available from provider" hint and never fabricates.
export type ProviderModelMetadata = {
  contextWindow: number;
  pricing: Partial<AIModelPricing>;
  found: boolean;
  source: string;
};

export function parseProviderModelMetadata(body: unknown): ProviderModelMetadata {
  const raw = body as
    | { context_window?: unknown; pricing?: unknown; source?: unknown }
    | null;
  const cw =
    typeof raw?.context_window === "number" &&
    Number.isInteger(raw.context_window) &&
    raw.context_window > 0 &&
    raw.context_window <= MAX_CONTEXT_WINDOW
      ? raw.context_window
      : 0;
  const pricing: Partial<AIModelPricing> = {};
  const rates = raw?.pricing as Record<string, unknown> | null | undefined;
  if (rates && typeof rates === "object") {
    for (const key of PRICING_RATE_KEYS) {
      const value = rates[key];
      if (typeof value === "number" && Number.isFinite(value) && value > 0) {
        pricing[key] = value;
      }
    }
  }
  return {
    contextWindow: cw,
    pricing,
    found: cw > 0 || Object.keys(pricing).length > 0,
    source: typeof raw?.source === "string" ? raw.source : "",
  };
}

export type MetadataApplyResult = {
  values: AIModelFormValues;
  filled: string[];
  unavailable: string[];
  kept: string[];
};

// applyProviderMetadata pre-fills EMPTY fields only — an admin's
// existing input is never overwritten. Per-field outcomes are reported
// so the dialog can hint what came from the provider.
export function applyProviderMetadata(
  v: AIModelFormValues,
  meta: ProviderModelMetadata,
): MetadataApplyResult {
  const next: AIModelFormValues = { ...v, pricing: { ...v.pricing } };
  const filled: string[] = [];
  const unavailable: string[] = [];
  const kept: string[] = [];

  if ((v.context_window ?? "").trim() === "") {
    if (meta.contextWindow > 0) {
      next.context_window = String(meta.contextWindow);
      filled.push("Context window");
    } else {
      unavailable.push("Context window");
    }
  } else {
    kept.push("Context window");
  }

  for (const key of PRICING_RATE_KEYS) {
    const label = PRICING_RATE_LABELS[key];
    if ((v.pricing[key] ?? "").trim() === "") {
      const value = meta.pricing[key];
      if (value !== undefined) {
        next.pricing[key] = String(value);
        filled.push(label);
      } else {
        unavailable.push(label);
      }
    } else {
      kept.push(label);
    }
  }
  return { values: next, filled, unavailable, kept };
}

export function formatMetadataResult(r: MetadataApplyResult): string {
  const parts: string[] = [];
  if (r.filled.length > 0) parts.push(`Prefilled: ${r.filled.join(", ")}.`);
  if (r.kept.length > 0) parts.push(`Kept your values for: ${r.kept.join(", ")}.`);
  if (r.unavailable.length > 0) parts.push(`Not available from provider: ${r.unavailable.join(", ")}.`);
  if (parts.length === 0) parts.push("Provider returned no metadata — fields left editable.");
  return parts.join(" ");
}

// --- Grant editor helpers ----------------------------------------------

export function grantedModelIds(models: AIModel[]): string[] {
  return models.map((m) => m.id);
}

export function grantDiff(current: string[], desired: string[]): { added: string[]; removed: string[] } {
  const currentSet = new Set(current);
  const desiredSet = new Set(desired);
  return {
    added: [...desiredSet].filter((id) => !currentSet.has(id)),
    removed: [...currentSet].filter((id) => !desiredSet.has(id)),
  };
}
