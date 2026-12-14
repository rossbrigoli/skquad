// S-224 (S-203 WP2): Cost Management page logic — pure, browser-
// independent helpers + API response types mirroring the WP1 control-plane
// contracts (control-plane/internal/httpapi/budgets.go, squash 9945941).
//
// Endpoints consumed:
//   GET  /api/v1/costs/summary?days=N        — scoped daily series + caller budget
//   GET  /api/v1/admin/budgets               — admin overview (platform + users)
//   PUT  /api/v1/admin/budgets/platform      — default / max / platform limit
//   PUT  /api/v1/admin/budgets/users/{id}    — per-user monthly budget
//
// The backend already enforces scoping (admins see everything, users only
// their squads/agents/models/providers) — the UI renders what it gets and
// only decides which TABS to show.

import type { UsageSeries } from "./usage";

// ---------------------------------------------------------------------------
// API response types (snake_case mirrors the Go JSON)
// ---------------------------------------------------------------------------

export type CostBudgetStatus = {
  user_id: string;
  email?: string;
  name?: string;
  monthly_budget_usd: number | null;
  mtd_cost: number;
  remaining_usd: number | null;
  over_budget: boolean;
  // S-321/WI-10: server-computed actual overrun (never clamped).
  // Null when within budget or unlimited. Prefer over client-side subtraction.
  overrun_usd?: number | null;
  updated_at?: string;
  updated_by?: string;
};

export type CostSummaryPayload = {
  scope: string;
  currency?: string;
  days: string[];
  mtd_start: string;
  total_cost: number;
  mtd_cost: number;
  running_cost: number;
  by_squad: UsageSeries[];
  by_agent: UsageSeries[];
  by_model: UsageSeries[];
  by_provider: UsageSeries[];
  budget?: CostBudgetStatus | null;
  // S-416: the cost over the requested from/to (the current month when
  // none was sent) and over the last 7 days up to today. A control plane
  // older than S-416 sends neither.
  range?: { from: string; to: string; cost: number };
  last7_cost?: number;
};

export type PlatformBudget = {
  default_monthly_usd: number | null;
  max_usd: number | null;
  platform_monthly_limit_usd: number | null;
  platform_mtd_cost: number;
  // S-321/WI-10: platform-wide actual overrun, reported separately
  // from per-user overrun. Null when within limit or no limit set.
  platform_overrun_usd?: number | null;
};

export type AdminBudgetsPayload = {
  platform: PlatformBudget;
  users: CostBudgetStatus[];
};

// PUT /admin/budgets/platform response: the knobs after the write plus
// clamped_user_budgets (count of user budgets pulled down to the new max)
// when the max was lowered.
export type PlatformBudgetPutResponse = {
  default_monthly_usd: number | null;
  max_usd: number | null;
  platform_monthly_limit_usd: number | null;
  clamped_user_budgets?: number;
};

// ---------------------------------------------------------------------------
// Tabs
// ---------------------------------------------------------------------------

export type CostTab = "cost" | "budget";

// resolveCostTab clamps the requested tab to what the caller may see:
// the Budget tab is platform-admin-only. Non-admins always fall back to
// the Cost tab (mirrors settings' resolveSettingsTab pattern).
export function resolveCostTab(tab: CostTab, isAdmin: boolean): CostTab {
  if (tab === "budget" && !isAdmin) return "cost";
  return tab;
}

// ---------------------------------------------------------------------------
// Chart grouping
// ---------------------------------------------------------------------------

// CostGroupSource picks which grouping the daily cost chart renders.
// The card requires squad, agent, model and provider breakdowns; a
// segmented control swaps the series set without a page reload.
export type CostGroupSource = "squads" | "agents" | "models" | "providers";

export const COST_GROUP_SOURCES: { id: CostGroupSource; label: string }[] = [
  { id: "squads", label: "Squads" },
  { id: "agents", label: "Agents" },
  { id: "models", label: "Models" },
  { id: "providers", label: "Providers" },
];

export function seriesForSource(payload: CostSummaryPayload | null, source: CostGroupSource): UsageSeries[] {
  if (!payload) return [];
  switch (source) {
    case "squads":
      return payload.by_squad ?? [];
    case "agents":
      return payload.by_agent ?? [];
    case "models":
      return payload.by_model ?? [];
    case "providers":
      return payload.by_provider ?? [];
  }
}

// ---------------------------------------------------------------------------
// Budget bar
// ---------------------------------------------------------------------------

export type BudgetBarModel = {
  hasBudget: boolean;
  spend: number;
  budget: number;
  // fraction of the budget consumed, clamped to [0, 1] for bar width.
  fraction: number;
  // true when spend exceeds the budget (bar renders over-budget).
  over: boolean;
  // remaining dollars; 0 when over budget.
  remaining: number;
};

// buildBudgetModel folds spend + budget into the horizontal bar model.
// A null/negative-or-missing budget means "no limit" → hasBudget false.
export function buildBudgetModel(spend: number, budget: number | null | undefined): BudgetBarModel {
  const s = Number.isFinite(spend) ? spend : 0;
  if (budget == null || budget <= 0) {
    return { hasBudget: false, spend: s, budget: 0, fraction: 0, over: false, remaining: 0 };
  }
  const over = s > budget;
  return {
    hasBudget: true,
    spend: s,
    budget,
    fraction: Math.min(1, Math.max(0, s / budget)),
    over,
    remaining: over ? 0 : budget - s,
  };
}

// ---------------------------------------------------------------------------
// Budget form parsing
// ---------------------------------------------------------------------------

// parseBudgetInput turns a form field into a knob value:
//   ""            → { clear: true }   (explicit null — no limit)
//   valid number  → { value: n }
//   anything else → { error: msg }
// Negative values and non-numbers are rejected client-side; the API
// repeats the check server-side.
export type BudgetInputResult =
  | { kind: "clear" }
  | { kind: "value"; value: number }
  | { kind: "error"; message: string };

export const MAX_BUDGET_USD = 1_000_000_000;

export function parseBudgetInput(raw: string): BudgetInputResult {
  const trimmed = (raw ?? "").trim();
  if (trimmed === "") return { kind: "clear" };
  const n = Number(trimmed);
  if (!Number.isFinite(n)) return { kind: "error", message: "must be a number or left empty for no limit" };
  if (n < 0) return { kind: "error", message: "must not be negative" };
  if (n > MAX_BUDGET_USD) return { kind: "error", message: "exceeds the accepted maximum" };
  return { kind: "value", value: n };
}

// knobToInput renders a stored knob back into a form field value
// (null/undefined → empty string = no limit).
export function knobToInput(value: number | null | undefined): string {
  return value == null ? "" : String(value);
}

// budgetKnobsChanged returns the PUT body containing only knobs whose
// parsed values differ from what is stored. Empty object = nothing to
// save. Errors are surfaced by the caller before this is consulted.
export function budgetKnobsChanged(
  current: PlatformBudget,
  next: { defaultMonthly: BudgetInputResult; max: BudgetInputResult; platformLimit: BudgetInputResult },
): Record<string, number | null> {
  const body: Record<string, number | null> = {};
  const add = (key: string, cur: number | null, res: BudgetInputResult) => {
    if (res.kind === "clear") {
      if (cur != null) body[key] = null;
    } else if (res.kind === "value") {
      if (cur !== res.value) body[key] = res.value;
    }
  };
  add("default_monthly_usd", current.default_monthly_usd, next.defaultMonthly);
  add("max_usd", current.max_usd, next.max);
  add("platform_monthly_limit_usd", current.platform_monthly_limit_usd, next.platformLimit);
  return body;
}

// ---------------------------------------------------------------------------
// Display helpers
// ---------------------------------------------------------------------------

// budgetLabel describes a user's budget state for tables.
export function budgetStatusLabel(status: CostBudgetStatus): string {
  if (status.monthly_budget_usd == null) return "No limit";
  return status.over_budget ? "Over budget" : "Within budget";
}

// scopeLabel maps the summary's scope to human text.
export function scopeLabel(scope: string | undefined): string {
  return scope === "all" ? "all squads (platform admin view)" : "your squads";
}

// ---------------------------------------------------------------------------
// S-400: one Save for the whole Budget tab
// ---------------------------------------------------------------------------

export type BudgetKnobInputs = { defaultMonthly: string; max: string; platformLimit: string };

export type BudgetSavePlan = {
  /** PUT /admin/budgets/platform body; empty when no knob changed. */
  platformBody: Record<string, number | null>;
  /** PUT /admin/budgets/users/{id} for each changed user, after the platform write. */
  userUpdates: { userId: string; value: number }[];
  /** Field key ("defaultMonthly", "max", "platformLimit" or "user:<id>") -> message. */
  errors: Record<string, string>;
};

export function budgetKnobInputs(platform: PlatformBudget): BudgetKnobInputs {
  return {
    defaultMonthly: knobToInput(platform.default_monthly_usd),
    max: knobToInput(platform.max_usd),
    platformLimit: knobToInput(platform.platform_monthly_limit_usd),
  };
}

// planBudgetSave validates every field of the Budget tab and works out the
// writes. User budgets are checked against the max as it will be after the
// save, since the platform write goes first.
export function planBudgetSave(
  payload: AdminBudgetsPayload,
  knobs: BudgetKnobInputs,
  users: Readonly<Record<string, string>>,
): BudgetSavePlan {
  const errors: Record<string, string> = {};
  const parsed = {
    defaultMonthly: parseBudgetInput(knobs.defaultMonthly),
    max: parseBudgetInput(knobs.max),
    platformLimit: parseBudgetInput(knobs.platformLimit),
  };
  for (const key of ["defaultMonthly", "max", "platformLimit"] as const) {
    const res = parsed[key];
    if (res.kind === "error") errors[key] = `Amount ${res.message}.`;
  }
  const knobsValid = Object.keys(errors).length === 0;
  const platformBody = knobsValid ? budgetKnobsChanged(payload.platform, parsed) : {};

  let nextMax = payload.platform.max_usd;
  if (parsed.max.kind === "value") nextMax = parsed.max.value;
  else if (parsed.max.kind === "clear") nextMax = null;

  const userUpdates: { userId: string; value: number }[] = [];
  for (const user of payload.users) {
    const raw = users[user.user_id];
    if (raw === undefined || raw === knobToInput(user.monthly_budget_usd)) continue;
    const res = parseBudgetInput(raw);
    const key = `user:${user.user_id}`;
    if (res.kind === "clear") {
      errors[key] = "Enter an amount. Users without one follow the default budget.";
    } else if (res.kind === "error") {
      errors[key] = `Amount ${res.message}.`;
    } else if (nextMax != null && res.value > nextMax) {
      errors[key] = `Above the maximum of ${nextMax.toFixed(2)}.`;
    } else if (res.value !== user.monthly_budget_usd) {
      userUpdates.push({ userId: user.user_id, value: res.value });
    }
  }
  return { platformBody, userUpdates, errors };
}

// budgetSpendRatio: this month's spend against the budget, for the spend
// bar (0..1, capped). Null when the user has no budget.
export function budgetSpendRatio(user: CostBudgetStatus): number | null {
  const budget = user.monthly_budget_usd;
  if (budget == null) return null;
  if (budget <= 0) return user.mtd_cost > 0 ? 1 : 0;
  return Math.min(1, Math.max(0, user.mtd_cost / budget));
}

// ---------------------------------------------------------------------------
// S-416: the three cards on the Cost tab (Costs board)
// ---------------------------------------------------------------------------

const MONTH_NAMES = [
  "January", "February", "March", "April", "May", "June",
  "July", "August", "September", "October", "November", "December",
];

function parseDay(day: string): Date | null {
  const [y, m, d] = day.split("-").map(Number);
  if (!Number.isInteger(y) || !Number.isInteger(m) || !Number.isInteger(d)) return null;
  return new Date(Date.UTC(y, m - 1, d));
}

const isoDay = (d: Date) => d.toISOString().slice(0, 10);

function daysInMonth(today: Date): number {
  return new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth() + 1, 0)).getUTCDate();
}

// isWholeMonth: the range is exactly the current calendar month (UTC).
export function isWholeMonth(from: string, to: string, today: Date): boolean {
  const y = today.getUTCFullYear();
  const m = today.getUTCMonth();
  return from === isoDay(new Date(Date.UTC(y, m, 1))) && to === isoDay(new Date(Date.UTC(y, m + 1, 0)));
}

// rangeDaysSoFar: days in [from, to] up to today, inclusive (at least 0).
export function rangeDaysSoFar(from: string, to: string, today: Date): number {
  const a = parseDay(from);
  const b = parseDay(to);
  if (!a || !b) return 0;
  const todayUtc = new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth(), today.getUTCDate()));
  const end = b < todayUtc ? b : todayUtc;
  return Math.max(0, Math.round((end.getTime() - a.getTime()) / 86_400_000) + 1);
}

// projectedMonthCost: month to date plus the rest of the month at the last
// 7 days' daily rate. Without last7 (an older control plane) the rate is
// this month's own average.
export function projectedMonthCost(mtd: number, last7: number | undefined, today: Date): number {
  const day = today.getUTCDate();
  const rest = daysInMonth(today) - day;
  const rate = last7 != null ? last7 / 7 : mtd / day;
  return mtd + rate * rest;
}

// wholeMoney: "$984", "$1,000" (the board rounds projections and limits).
export function wholeMoney(n: number, money: (n: number) => string): string {
  return money(Math.round(n)).replace(/\.00$/, "");
}

export type CostCard = {
  label: string;
  value: string;
  sub: string;
  /** Short range in the card's corner, when it is not the month. */
  aside?: string;
  /** Spend against a limit, 0–100. */
  meter?: { pct: number; over: boolean };
  attention?: boolean;
};

export type CostCardsInput = {
  summary: CostSummaryPayload;
  range: { from: string; to: string };
  today: Date;
  isAdmin: boolean;
  platform?: PlatformBudget | null;
  money: (n: number) => string;
  shortRange: (from: string, to: string) => string;
};

function spanCard({ summary, range, today, isAdmin, money, shortRange }: CostCardsInput): CostCard {
  const scope = isAdmin ? "whole platform" : "your squads";
  const shown = summary.range ?? (isWholeMonth(range.from, range.to, today) ? { ...range, cost: summary.mtd_cost } : null);
  const from = shown?.from ?? range.from;
  const to = shown?.to ?? range.to;
  const value = shown ? money(shown.cost) : "—";
  if (isWholeMonth(from, to, today)) {
    return {
      label: `${MONTH_NAMES[today.getUTCMonth()]} to date`,
      value,
      sub: `${today.getUTCDate()} of ${daysInMonth(today)} days · ${scope}`,
    };
  }
  const n = rangeDaysSoFar(from, to, today);
  return { label: "Cost", value, sub: `${n} ${n === 1 ? "day" : "days"} · ${scope}`, aside: shortRange(from, to) };
}

function projectionCard({ summary, today, money }: CostCardsInput, projected: number): CostCard {
  return {
    label: `Projected for ${MONTH_NAMES[today.getUTCMonth()]}`,
    value: wholeMoney(projected, money),
    sub: summary.last7_cost != null ? "at the last 7 days' rate" : "at this month's daily rate",
  };
}

function projectionNote(projected: number, limit: number): string {
  if (projected > limit) return "projection is over the limit";
  if (projected >= limit * 0.9) return "projection is close to the limit";
  return "projection is within the limit";
}

function limitCard({ summary, isAdmin, platform, money }: CostCardsInput, projected: number): CostCard {
  const label = isAdmin ? "Platform limit" : "My monthly budget";
  const limit = isAdmin ? platform?.platform_monthly_limit_usd : summary.budget?.monthly_budget_usd;
  const spent = isAdmin ? (platform?.platform_mtd_cost ?? summary.mtd_cost) : summary.mtd_cost;
  if (limit == null) {
    return {
      label,
      value: "No limit",
      sub: isAdmin ? "set one on the Budget tab" : "ask a platform admin to set one",
    };
  }
  const pct = limit > 0 ? (spent / limit) * 100 : 100;
  if (spent > limit) {
    return {
      label,
      value: wholeMoney(limit, money),
      sub: `${money(spent - limit)} over this month`,
      meter: { pct: 100, over: true },
      attention: true,
    };
  }
  return {
    label,
    value: wholeMoney(limit, money),
    sub: `${money(limit - spent)} left · ${projectionNote(projected, limit)}`,
    meter: { pct: Math.min(100, pct), over: false },
  };
}

// costCards: "<Month> to date" (or the picked range), "Projected for
// <Month>", and the platform limit (admins) or the caller's own budget.
export function costCards(input: CostCardsInput): CostCard[] {
  const projected = projectedMonthCost(input.summary.mtd_cost, input.summary.last7_cost, input.today);
  return [spanCard(input), projectionCard(input, projected), limitCard(input, projected)];
}

// costGroupNoun: "squad"/"squads" etc. for the legend head.
export function costGroupNoun(source: CostGroupSource, count: number): string {
  const one = source.replace(/s$/, "");
  return count === 1 ? one : source;
}
