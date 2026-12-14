// Skquad UI v3 (S-398): pure helpers for the agent page header and composer.

import type { AgentBrowser } from "./api";
import type { AIModel } from "./aimodels";
import { findModelById, modelLabel } from "./agentLlm";
import { browserChip } from "./browserState";
import { modelDefaultThinkingLevel, modelThinkingLevels, type ThinkingLevel } from "./thinking";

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

// agentModelInfo: the name, context window and thinking capability of
// the agent's primary model. The model list the viewer can see
// (/models/me) may not include the binding (revoked since, or bound by an
// admin), so the agent payload's own model name is the fallback. A raw
// model id is never shown. thinkingLevels (S-438) is the bound model's
// accepted reasoning_effort set — empty means the UI must hide every
// thinking control for this agent. defaultThinkingLevel (0082) is the
// model's registered default, used to pre-select for agents without an
// explicit level.
export function agentModelInfo(
  models: readonly AIModel[] | null | undefined,
  agent: { ai_model_id?: string; model?: string } | undefined,
): { label: string; contextWindow: number | null; thinkingLevels: ThinkingLevel[]; defaultThinkingLevel: ThinkingLevel | null } {
  const model = findModelById([...(models ?? [])], agent?.ai_model_id);
  if (model)
    return {
      label: modelLabel(model),
      contextWindow: model.context_window > 0 ? model.context_window : null,
      thinkingLevels: modelThinkingLevels(model),
      defaultThinkingLevel: modelDefaultThinkingLevel(model),
    };
  if (agent?.model) return { label: agent.model, contextWindow: null, thinkingLevels: [], defaultThinkingLevel: null };
  return { label: agent?.ai_model_id ? "Model unavailable" : "No model set", contextWindow: null, thinkingLevels: [], defaultThinkingLevel: null };
}

// browserIndicator: the header's Browser pill. null hides it (no browser,
// or the platform does not report per-agent browsers). S-416: the pill
// reads just "Browser" with a dot, green when the browser is online and
// gray otherwise (Ross, design board); the state word and the S-375
// detail, including why a browser failed, are in the tooltip and the
// accessible name.
export function browserIndicator(
  browser: AgentBrowser | null | undefined,
): { state: string; online: boolean; label: string; title: string } | null {
  const chip = browserChip(browser);
  if (!chip || !browser) return null;
  const state = chip.label.toLowerCase();
  return {
    state: browser.state,
    online: browser.state === "online",
    label: `Browser ${state}`,
    title: `Browser ${state}: ${chip.detail}`,
  };
}

// S-398: the sub-agent thread panel beside the chat is resizable. The panel
// keeps at least 320px, the chat at least 380px; the chosen width is
// remembered per browser.
export const SIDE_PANEL_MIN = 320;
export const SIDE_PANEL_DEFAULT = 480;
export const CHAT_MIN = 380;
export const SIDE_PANEL_STORAGE_KEY = "skquad.agent.sidePanelWidth";

export function clampSideWidth(width: number, containerWidth: number): number {
  const max = Math.max(SIDE_PANEL_MIN, containerWidth - CHAT_MIN);
  return Math.round(Math.min(max, Math.max(SIDE_PANEL_MIN, width)));
}

// storedSideWidth reads the remembered width; anything unusable falls back
// to the default.
export function storedSideWidth(raw: string | null | undefined): number {
  const n = Number.parseInt(raw ?? "", 10);
  return Number.isFinite(n) && n >= SIDE_PANEL_MIN ? n : SIDE_PANEL_DEFAULT;
}
