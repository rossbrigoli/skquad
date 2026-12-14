// S-178: per-agent thinking level helpers for the agent screen composer.
// S-438: the selectable set is now MODEL-DRIVEN — a model declares the
// reasoning_effort values it accepts at registration (thinking_levels);
// the composer and settings only offer those, and show no thinking control
// at all when the bound model has none (gpt-4.1-mini class models reject
// reasoning_effort outright at the provider).

/** The candidate set offered at model registration. */
export const THINKING_LEVEL_OPTIONS = ["minimal", "low", "medium", "high"] as const;

/** Legacy fallback set used when the bound model's capabilities are unknown. */
export const THINKING_LEVELS = ["low", "medium", "high"] as const;

export type ThinkingLevel = (typeof THINKING_LEVEL_OPTIONS)[number];

export const DEFAULT_THINKING_LEVEL: ThinkingLevel = "medium";

/** Narrow an arbitrary value to a known thinking level (null if unknown). */
export function asThinkingLevel(value: unknown): ThinkingLevel | null {
  const v = typeof value === "string" ? value.trim().toLowerCase() : "";
  return (THINKING_LEVEL_OPTIONS as readonly string[]).includes(v)
    ? (v as ThinkingLevel)
    : null;
}

/** The ordered thinking levels a model declares (S-438). Unknown,
 * malformed or empty entries are dropped; an empty result means the model
 * supports no thinking knob and no reasoning_effort must ever be sent. */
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

/** Median of a levels list ("medium" for the legacy set). */
export function defaultThinkingLevel(levels: readonly ThinkingLevel[]): ThinkingLevel {
  if (levels.length === 0) return DEFAULT_THINKING_LEVEL;
  return levels[Math.floor((levels.length - 1) / 2)];
}

/** Normalize a stored thinking_level to a selectable level. When the
 * bound model's allowed levels are known they decide; otherwise the
 * legacy set applies. Unknown, empty or now-unavailable values fall back
 * to the median of the allowed set so the UI always shows a valid
 * selection. */
export function resolveThinkingLevel(
  value: unknown,
  allowed?: readonly ThinkingLevel[],
): ThinkingLevel {
  const levels: readonly ThinkingLevel[] =
    allowed && allowed.length > 0 ? allowed : THINKING_LEVELS;
  const level = asThinkingLevel(value);
  if (level && (levels as readonly string[]).includes(level)) return level;
  return defaultThinkingLevel(levels);
}

/** Human label for a level (capitalized). */
export function thinkingLevelLabel(level: ThinkingLevel): string {
  return level.charAt(0).toUpperCase() + level.slice(1);
}
