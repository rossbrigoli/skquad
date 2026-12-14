// S-401 — Settings → AI models: the model landscape chart, the provider
// health list and the per-provider model tables. Pure helpers so the
// geometry and labels are unit-testable without a DOM.

import type { AIProvider } from "./api";
import type { AIModel } from "./aimodels";
import { PROVIDER_KINDS } from "./providerKinds";
import { OTHER_COLOR, SERIES_SLOTS, seriesColor } from "./usage";

// One agent bound to a model, from GET /ai-models?include=usage. An
// older control plane omits used_by; the UI then shows "—".
export type ModelBinding = {
  agent_id: string;
  agent_name: string;
  squad_id: string;
  slot: string;
};

export type AIModelWithUsage = AIModel & { used_by?: ModelBinding[] };

export const AI_MODELS_USAGE_PATH = "/ai-models?include=usage";

// isPositive: a real number above zero (false for 0, NaN and missing values).
function isPositive(n: number | null | undefined): boolean {
  return typeof n === "number" && n > 0;
}

// formatTokens renders a token count compactly: 8192 → "8K",
// 200000 → "200K", 1048576 → "1M", 2000000 → "2M". 0 or less is "—".
export function formatTokens(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "—";
  if (n < 1000) return String(Math.round(n));
  if (n < 1_000_000) return `${trimNumber(n / 1000)}K`;
  return `${trimNumber(n / 1_000_000)}M`;
}

function trimNumber(v: number): string {
  if (v >= 100) return String(Math.round(v));
  return String(Math.round(v * 10) / 10);
}

// formatPerMillion renders a per-1M-token price. Missing is "—", zero is
// "Free"; prices keep two decimals, sub-cent prices up to four.
export function formatPerMillion(raw: unknown): string {
  if (raw === null || raw === undefined || raw === "") return "—";
  const v = Number(raw);
  if (!Number.isFinite(v) || v < 0) return "—";
  if (v === 0) return "Free";
  const digits = v < 0.1 ? 4 : 2;
  return `$${v.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: digits })}`;
}

function rate(
  m: AIModel,
  key: "input_per_1m" | "output_per_1m",
): number | undefined {
  const raw = m.pricing?.[key];
  if (raw === null || raw === undefined) return undefined;
  const v = Number(raw);
  return Number.isFinite(v) && v >= 0 ? v : undefined;
}

// pricePair renders "in / out" per 1M, e.g. "$5.00 / $25.00".
export function pricePair(m: AIModel): string {
  return `${formatPerMillion(m.pricing?.input_per_1m)} / ${formatPerMillion(m.pricing?.output_per_1m)}`;
}

// providerSummary is the provider card's one line: models and agents.
export function providerSummary(models: AIModelWithUsage[]): string {
  const agents = new Set(models.flatMap((m) => (m.used_by ?? []).map((b) => b.agent_id)));
  const known = models.some((m) => m.used_by !== undefined);
  const modelPart = `${models.length} ${models.length === 1 ? "model" : "models"}`;
  if (!known) return modelPart;
  if (agents.size === 0) return `${modelPart} · unused`;
  return `${modelPart} · ${agents.size} ${agents.size === 1 ? "agent" : "agents"}`;
}

// usedByLabel summarises the agents bound to a model: "—" for an old
// control plane, "No agents" when nothing binds it, "Fallback for N
// agents" when every binding is a fallback, else up to two names and a
// "+N" tail. Fallback bindings among primaries carry "(fallback)".
export function usedByLabel(usedBy: ModelBinding[] | undefined): string {
  if (!usedBy) return "—";
  if (usedBy.length === 0) return "No agents";
  if (usedBy.every((b) => b.slot === "fallback")) {
    const n = agentCount(usedBy);
    return `Fallback for ${n} ${n === 1 ? "agent" : "agents"}`;
  }
  const names = usedBy.map((b) =>
    b.slot === "fallback" ? `${b.agent_name} (fallback)` : b.agent_name,
  );
  if (names.length <= 2) return names.join(", ");
  return `${names.slice(0, 2).join(", ")} +${names.length - 2}`;
}

// agentCount counts distinct agents (an agent bound as primary and
// fallback to the same model counts once).
export function agentCount(usedBy: ModelBinding[] | undefined): number {
  if (!usedBy) return 0;
  return new Set(usedBy.map((b) => b.agent_id)).size;
}

// supportsLabel lists what a model supports beyond text.
export function supportsLabel(m: AIModel): string[] {
  const out: string[] = [];
  if (m.supports_tools) out.push("Tools");
  if (m.supports_vision) out.push("Vision");
  // S-438: thinking badge names the accepted effort values so the
  // landscape shows at a glance which models have a thinking knob.
  const levels = (m.thinking_levels ?? []).filter((l) => typeof l === "string" && l.trim() !== "");
  if (levels.length > 0) out.push(`Thinking: ${levels.join("/")}`);
  return out;
}

// providerColors assigns each provider that has models a categorical slot
// in provider-list order (colour follows the provider, never its rank).
// Past eight providers the rest share the "Other" grey.
export function providerColors(
  providers: AIProvider[],
  models: AIModel[],
): Map<string, string> {
  const withModels = new Set(models.map((m) => m.provider_id));
  const ordered = providers.filter((p) => withModels.has(p.id));
  const fold = ordered.length > SERIES_SLOTS;
  const colors = new Map<string, string>();
  ordered.forEach((p, i) => {
    colors.set(
      p.id,
      fold && i >= SERIES_SLOTS - 1 ? OTHER_COLOR : seriesColor(i),
    );
  });
  return colors;
}

export type LandscapePoint = {
  id: string;
  name: string;
  providerId: string;
  providerName: string;
  color: string;
  context: number;
  input: number | undefined;
  output: number;
  agents: number;
  usedBy: string;
  // free models (output price 0) sit on a band under the plot, because a
  // log price axis has no zero.
  free: boolean;
};

export type LandscapeLegendEntry = {
  id: string;
  name: string;
  color: string;
  count: number;
};

export type Landscape = {
  points: LandscapePoint[];
  legend: LandscapeLegendEntry[];
  // models left off the chart: no context window or no output price.
  unplotted: string[];
  // price runs across, context window up; both log scales.
  priceDomain: [number, number];
  contextDomain: [number, number];
  priceTicks: number[];
  contextTicks: number[];
};

// buildLandscape places every active model with a context window and an
// output price: across = output price per 1M, up = context window (both
// log), dot size = agents bound. Deprecated models are left out.
export function buildLandscape(
  providers: AIProvider[],
  models: AIModelWithUsage[],
): Landscape {
  const active = models.filter((m) => m.status !== "deprecated");
  const colors = providerColors(providers, active);
  const names = new Map(providers.map((p) => [p.id, p.name]));
  const points: LandscapePoint[] = [];
  const unplotted: string[] = [];
  for (const m of active) {
    const output = rate(m, "output_per_1m");
    const name = m.display_name || m.model_name;
    if (!isPositive(m.context_window) || output === undefined) {
      unplotted.push(name);
      continue;
    }
    points.push({
      id: m.id,
      name,
      providerId: m.provider_id,
      providerName: names.get(m.provider_id) ?? "Unknown provider",
      color: colors.get(m.provider_id) ?? OTHER_COLOR,
      context: m.context_window,
      input: rate(m, "input_per_1m"),
      output,
      agents: agentCount(m.used_by),
      usedBy: usedByLabel(m.used_by),
      free: output === 0,
    });
  }
  const legend: LandscapeLegendEntry[] = [];
  for (const p of providers) {
    const count = points.filter((pt) => pt.providerId === p.id).length;
    if (count > 0)
      legend.push({
        id: p.id,
        name: p.name,
        color: colors.get(p.id) ?? OTHER_COLOR,
        count,
      });
  }
  const contexts = points.map((p) => p.context);
  const prices = points.filter((p) => !p.free).map((p) => p.output);
  const contextDomain = decadeDomain(contexts, [1_000, 1_000_000]);
  const priceDomain = decadeDomain(prices, [0.1, 100]);
  return {
    points,
    legend,
    unplotted,
    priceDomain,
    contextDomain,
    priceTicks: decadeTicks(priceDomain),
    contextTicks: decadeTicks(contextDomain),
  };
}

// decadeDomain widens [min, max] out to whole powers of ten, so the axis
// ticks land on round numbers. An empty list falls back to `fallback`.
export function decadeDomain(
  values: number[],
  fallback: [number, number],
): [number, number] {
  const positive = values.filter((v) => v > 0);
  if (positive.length === 0) return fallback;
  let lo = 10 ** Math.floor(Math.log10(Math.min(...positive)));
  let hi = 10 ** Math.ceil(Math.log10(Math.max(...positive)));
  if (hi <= lo) hi = lo * 10;
  // snap away float noise (10 ** -1 is 0.1, but 10 ** -2 is 0.01 + ε)
  lo = Number(lo.toPrecision(1));
  hi = Number(hi.toPrecision(1));
  return [lo, hi];
}

export function decadeTicks([lo, hi]: [number, number]): number[] {
  const ticks: number[] = [];
  for (
    let e = Math.round(Math.log10(lo));
    e <= Math.round(Math.log10(hi));
    e++
  ) {
    ticks.push(Number((10 ** e).toPrecision(1)));
  }
  return ticks;
}

// logPosition maps v onto [0, 1] across a log domain (clamped).
export function logPosition(v: number, [lo, hi]: [number, number]): number {
  if (v <= lo) return 0;
  if (v >= hi) return 1;
  return (Math.log10(v) - Math.log10(lo)) / (Math.log10(hi) - Math.log10(lo));
}

// dotRadius grows with the square root of the agent count so area, not
// radius, tracks the number: 0 agents → 5px, 1 → 7px, 4 → 10px, capped.
export function dotRadius(agents: number): number {
  return Math.min(
    16,
    5 + 2 * Math.sqrt(Math.max(0, agents)) + (agents > 0 ? 0.5 : 0),
  );
}

export function formatPriceTick(v: number): string {
  return `$${v}`;
}

// --- provider health ---------------------------------------------------

export type ProviderHealth =
  | { state: "checking" }
  | { state: "ok"; latencyMs: number }
  | { state: "bad"; reason: string; latencyMs: number; detail?: string }
  | { state: "skipped" };

// latencyLabel renders a probe round trip: "212 ms", "1.4 s".
export function latencyLabel(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return "—";
  if (ms < 1000) return `${Math.round(ms)} ms`;
  return `${(Math.round(ms / 100) / 10).toFixed(1)} s`;
}

// providerHost shows the host of a provider's base URL (the full URL
// stays in the row's title); unparsable URLs come back as they are.
export function providerHost(baseUrl: string): string {
  try {
    const u = new URL(baseUrl);
    return u.host;
  } catch {
    return baseUrl;
  }
}

// providerKindLabel names the API family in words (the same labels as
// the provider form's Kind dropdown).
export function providerKindLabel(kind: string): string {
  return (
    PROVIDER_KINDS.find((k) => k.value === kind)?.label ?? (kind || "Unknown")
  );
}
