// Skquad UI v3 (S-398): pure helpers for the agent page header and composer.

import type { AgentBrowser } from "./api";
import type { AIModel } from "./aimodels";
import { findModelById, modelLabel } from "./agentLlm";
import { browserChip } from "./browserState";

// formatTokensShort: "950", "42.1k", "200k", "1.2M". Whole thousands drop
// the decimal so a context window reads "200k", not "200.0k".
export function formatTokensShort(n: number): string {
  const abs = Math.abs(n);
  const unit = (value: number, suffix: string) => {
    const fixed = value.toFixed(1);
    return `${fixed.endsWith(".0") ? fixed.slice(0, -2) : fixed}${suffix}`;
  };
  if (abs >= 1_000_000) return unit(n / 1_000_000, "M");
  if (abs >= 1_000) return unit(n / 1_000, "k");
  return String(Math.round(n));
}

export type ContextUsage = {
  // "42.1k / 200k", or "42.1k" when the window is unknown, or "" with no
  // agent turn yet.
  readonly label: string;
  // 0..1 share of the window used; null when either side is unknown.
  readonly ratio: number | null;
  // Bar colour: past 75% the window is getting tight, past 90% the next
  // turns will compact or fail.
  readonly level: "ok" | "warn" | "high";
  readonly title: string;
};

export function contextUsage(tokens: number | null, window: number | null | undefined): ContextUsage {
  const hasWindow = typeof window === "number" && window > 0;
  if (tokens === null) {
    return {
      label: "",
      ratio: hasWindow ? 0 : null,
      level: "ok",
      title: hasWindow ? `No agent turn yet · ${formatTokensShort(window)} token window` : "No agent turn yet",
    };
  }
  if (!hasWindow) {
    return {
      label: formatTokensShort(tokens),
      ratio: null,
      level: "ok",
      title: `${tokens.toLocaleString("en-US")} tokens of context in the last agent turn`,
    };
  }
  const ratio = Math.min(1, tokens / window);
  let level: ContextUsage["level"] = "ok";
  if (ratio > 0.9) level = "high";
  else if (ratio > 0.75) level = "warn";
  return {
    label: `${formatTokensShort(tokens)} / ${formatTokensShort(window)}`,
    ratio,
    level,
    title: `${tokens.toLocaleString("en-US")} of ${window.toLocaleString("en-US")} tokens (${Math.round(
      ratio * 100,
    )}%) used by the last agent turn`,
  };
}

// agentModelInfo: the name and context window of the agent's primary model.
// The model list the viewer can see (/models/me) may not include the
// binding (revoked since, or bound by an admin), so the agent payload's own
// model name is the fallback. A raw model id is never shown.
export function agentModelInfo(
  models: readonly AIModel[] | null | undefined,
  agent: { ai_model_id?: string; model?: string } | undefined,
): { label: string; contextWindow: number | null } {
  const model = findModelById([...(models ?? [])], agent?.ai_model_id);
  if (model) return { label: modelLabel(model), contextWindow: model.context_window > 0 ? model.context_window : null };
  if (agent?.model) return { label: agent.model, contextWindow: null };
  return { label: agent?.ai_model_id ? "Model unavailable" : "No model set", contextWindow: null };
}

// browserIndicator: the header's Browser pill. null hides it (no browser,
// or the platform does not report per-agent browsers). The tooltip carries
// the S-375 detail, including why a browser failed.
export function browserIndicator(
  browser: AgentBrowser | null | undefined,
): { state: string; label: string; title: string } | null {
  const chip = browserChip(browser);
  if (!chip || !browser) return null;
  return { state: browser.state, label: `Browser ${chip.label.toLowerCase()}`, title: chip.detail };
}
