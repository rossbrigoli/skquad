// S-178: per-agent thinking level helpers for the agent screen composer.
// S-438 + 0082: thinking levels are MODEL-DEFINED. The admin registers an
// ordered list of effort tokens per model (GPT-6.1 Sol: low/medium/high/
// xhigh/max; gpt-4.1-mini: none) and marks one as the model's default.
// The UI offers exactly that list — and no thinking control at all when
// the model has none — because providers expose no capability API and
// sending an unsupported reasoning_effort fails the whole request.

/** A thinking level is any model-declared token. */
export type ThinkingLevel = string;

/** Quick-add suggestions for the registration list editor (not a limit). */
export const THINKING_LEVEL_SUGGESTIONS = ["minimal", "low", "medium", "high"] as const;

/** Legacy fallback set used only when the bound model's capabilities are
 * unknown (model list not loaded / model not visible). */
export const LEGACY_THINKING_LEVELS = ["low", "medium", "high"] as const;

export const DEFAULT_THINKING_LEVEL: ThinkingLevel = "medium";

/** Token grammar, mirroring the API: lowercase start, then lowercase
 * alphanumerics/underscore/hyphen, max 32 chars. */
const LEVEL_RE = /^[a-z][a-z0-9_-]{0,31}$/;

/** Normalize an arbitrary value to a level token ("" → null). */
export function asThinkingLevel(value: unknown): ThinkingLevel | null {
  const v = typeof value === "string" ? value.trim().toLowerCase() : "";
  return LEVEL_RE.test(v) ? v : null;
}

/** The ordered thinking levels a model declares (S-438). Malformed or
 * duplicate entries are dropped; empty means the model supports no
 * thinking knob and reasoning_effort must never be sent for it. */
export function modelThinkingLevels(
  model: { thinking_levels?: string[] | null } | null | undefined,
): ThinkingLevel[] {
  const raw = Array.isArray(model?.thinking_levels) ? model!.thinking_levels : [];
  const out: ThinkingLevel[] = [];
  for (const entry of raw) {
    const level = asThinkingLevel(entry);
    if (level && !out.includes(level)) out.push(level);
  }
  return out;
}

/** The model's registered default level, if it is one of its own levels. */
export function modelDefaultThinkingLevel(
  model: { thinking_levels?: string[] | null; default_thinking_level?: string | null } | null | undefined,
): ThinkingLevel | null {
  const levels = modelThinkingLevels(model);
  const def = asThinkingLevel(model?.default_thinking_level);
  return def && levels.includes(def) ? def : null;
}

/** Median of a levels list ("medium" for the legacy three). */
export function defaultThinkingLevel(levels: readonly ThinkingLevel[]): ThinkingLevel {
  if (levels.length === 0) return DEFAULT_THINKING_LEVEL;
  return levels[Math.floor((levels.length - 1) / 2)];
}

/** Normalize a stored thinking_level to a selectable level. When the
 * bound model's allowed levels are known they decide — an unknown or
 * now-absent value falls back to the model's default (or the median).
 * Without a model set the legacy vocabulary applies. */
export function resolveThinkingLevel(
  value: unknown,
  allowed?: readonly ThinkingLevel[],
  modelDefault?: ThinkingLevel | null,
): ThinkingLevel {
  const level = asThinkingLevel(value);
  if (allowed && allowed.length > 0) {
    if (level && allowed.includes(level)) return level;
    if (modelDefault && allowed.includes(modelDefault)) return modelDefault;
    return defaultThinkingLevel(allowed);
  }
  const v = level ?? "";
  return (LEGACY_THINKING_LEVELS as readonly string[]).includes(v)
    ? v
    : DEFAULT_THINKING_LEVEL;
}

/** Human label for a level: first letter capitalized (xhigh → Xhigh). */
export function thinkingLevelLabel(level: ThinkingLevel): string {
  return level.charAt(0).toUpperCase() + level.slice(1);
}
