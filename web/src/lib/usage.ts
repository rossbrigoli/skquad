// Skquad UI v2 — dashboard usage (S-190) pure logic.
// Mirrors GET /api/v1/dashboard/usage and folds the server's daily series
// into a stacked-bar chart model. All math lives here so it is unit-testable
// without React; BarChart.tsx only renders this model.

export type UsagePoint = {
  day: string;
  input_tokens: number;
  output_tokens: number;
  tokens: number;
  cost: number;
};

export type UsageSeries = {
  id: string;
  name: string;
  squad_id?: string;
  squad_name?: string;
  points: UsagePoint[];
};

export type ProviderModelUsage = {
  model: string;
  tokens: number;
  cost: number;
};

export type ProviderUsage = {
  provider_id: string;
  provider_name: string;
  tokens: number;
  cost: number;
  models: ProviderModelUsage[];
};

export type PlatformUsage = {
  total_cost: number;
  mtd_cost: number;
  users: number;
  agents: number;
};

export type DashboardUsagePayload = {
  scope: string;
  days: string[];
  mtd_start: string;
  currency?: string;
  squad_mtd_cost: number;
  by_squad: UsageSeries[];
  by_agent: UsageSeries[];
  providers: ProviderUsage[];
  platform?: PlatformUsage | null;
  /** S-399: cost over the requested from/to (default: this month), same scope as the series. */
  range?: { from: string; to: string; cost: number };
};

export type ChartMode = "tokens" | "cost";

// S-201: the single Daily Usage chart folds the old per-squad and per-agent
// histograms into one; this toggle picks which series set is rendered.
export type ChartSource = "squads" | "agents";

const MONTH_SHORT = [
  "Jan",
  "Feb",
  "Mar",
  "Apr",
  "May",
  "Jun",
  "Jul",
  "Aug",
  "Sep",
  "Oct",
  "Nov",
  "Dec",
];

// formatDayLabel renders an ISO "YYYY-MM-DD" axis day as "DD-MMM"
// (e.g. "2026-10-01" → "01-Oct"). Anything unparseable falls back to
// the raw string so the axis never shows garbage numbers.
export function formatDayLabel(day: string): string {
  const parts = (day ?? "").split("-");
  if (parts.length !== 3) return day;
  const monthIndex = Number(parts[1]) - 1;
  const dd = parts[2];
  if (!Number.isInteger(monthIndex) || monthIndex < 0 || monthIndex > 11 || !dd) {
    return day;
  }
  return `${dd}-${MONTH_SHORT[monthIndex]}`;
}

// S-399: categorical series colours are theme tokens (--series-1..8 in
// globals.css), a palette validated for colour-vision deficiency on both
// the light and the dark surface; the dark steps are muted. Slots are
// assigned in a fixed order, never cycled: past SERIES_SLOTS series, the
// smallest fold into one grey "Other" segment.
export const SERIES_SLOTS = 8;
export const OTHER_COLOR = "var(--series-other)";

export function seriesColor(slot: number): string {
  return `var(--series-${(slot % SERIES_SLOTS) + 1})`;
}

export function pointValue(point: UsagePoint | undefined, mode: ChartMode): number {
  if (!point) return 0;
  return mode === "cost" ? (point.cost ?? 0) : (point.tokens ?? 0);
}

export type ChartSegment = {
  name: string;
  color: string;
  value: number;
  offset: number;
  /** For the "Other" segment: the folded series and their values that day. */
  parts?: { name: string; value: number }[];
};

export type ChartColumn = {
  day: string;
  total: number;
  segments: ChartSegment[];
};

export type ChartLegendEntry = {
  name: string;
  color: string;
  /** The series' total over the window, shown beside its name. */
  total: number;
  /** For "Other": the names folded into it. */
  members?: string[];
};

export type ChartModel = {
  columns: ChartColumn[];
  maxTotal: number;
  legend: ChartLegendEntry[];
  hasData: boolean;
  /** Series with nothing in the window, so every series is accounted for. */
  idle: string[];
  /**
   * S-400: every series, largest total first, with the colour it is drawn
   * in (its own slot, the "Other" grey, or none when idle). Powers the
   * series list beside the Cost management chart.
   */
  all: ChartLegendEntry[];
};

type IndexedSeries = { name: string; byDay: Map<string, UsagePoint>; total: number };

// splitSeries orders the series with usage into the ones drawn in their own
// colour and the ones folded into "Other". Drawn series keep the server's
// order (by name), so a series keeps its colour while the set is unchanged.
function splitSeries(active: IndexedSeries[]): { shown: IndexedSeries[]; folded: IndexedSeries[] } {
  if (active.length <= SERIES_SLOTS) return { shown: active, folded: [] };
  const keep = new Set([...active].sort((a, b) => b.total - a.total).slice(0, SERIES_SLOTS - 1));
  return {
    shown: active.filter((s) => keep.has(s)),
    folded: active.filter((s) => !keep.has(s)),
  };
}

// buildStackedChart folds aligned series into per-day stacked columns.
// `days` is the server-provided axis; each series' points are expected to
// align 1:1 with it (the control-plane zero-fills), but we index by day
// string defensively so a misaligned payload degrades to zeros, not
// wrong bars.
export function buildStackedChart(days: string[], series: UsageSeries[], mode: ChartMode): ChartModel {
  const indexed: IndexedSeries[] = series.map((s) => {
    const byDay = new Map<string, UsagePoint>();
    for (const p of s.points ?? []) byDay.set(p.day, p);
    const total = days.reduce((acc, day) => acc + pointValue(byDay.get(day), mode), 0);
    return { name: s.name || s.id, byDay, total };
  });
  const active = indexed.filter((s) => s.total > 0);
  const idle = indexed.filter((s) => s.total <= 0).map((s) => s.name);
  const { shown, folded } = splitSeries(active);

  const legend: ChartLegendEntry[] = shown.map((s, i) => ({ name: s.name, color: seriesColor(i), total: s.total }));
  const otherName = `Other (${folded.length})`;
  if (folded.length > 0) {
    legend.push({
      name: otherName,
      color: OTHER_COLOR,
      total: folded.reduce((acc, s) => acc + s.total, 0),
      members: folded.map((s) => s.name),
    });
  }

  let maxTotal = 0;
  const columns: ChartColumn[] = days.map((day) => {
    const segments: ChartSegment[] = [];
    let total = 0;
    shown.forEach((s, i) => {
      const value = pointValue(s.byDay.get(day), mode);
      if (value <= 0) return;
      segments.push({ name: s.name, color: legend[i].color, value, offset: total });
      total += value;
    });
    const parts = folded
      .map((s) => ({ name: s.name, value: pointValue(s.byDay.get(day), mode) }))
      .filter((part) => part.value > 0);
    if (parts.length > 0) {
      const value = parts.reduce((acc, part) => acc + part.value, 0);
      segments.push({ name: otherName, color: OTHER_COLOR, value, offset: total, parts });
      total += value;
    }
    maxTotal = Math.max(maxTotal, total);
    return { day, total, segments };
  });

  const colorOf = new Map<IndexedSeries, string>();
  shown.forEach((s, i) => colorOf.set(s, seriesColor(i)));
  folded.forEach((s) => colorOf.set(s, OTHER_COLOR));
  const all = [...indexed]
    .sort((a, b) => b.total - a.total || a.name.localeCompare(b.name))
    .map((s) => ({ name: s.name, color: colorOf.get(s) ?? "", total: s.total }));

  return { columns, maxTotal, legend, hasData: maxTotal > 0, idle, all };
}

// providerUsageByIndex maps provider_id → usage so the dashboard can
// annotate its existing provider list without re-finding entries.
export function providerUsageMap(providers: ProviderUsage[] | undefined): Map<string, ProviderUsage> {
  const map = new Map<string, ProviderUsage>();
  for (const p of providers ?? []) map.set(p.provider_id, p);
  return map;
}

// S-230: rolling-window cost lookups. The usage payload already covers
// the last 30 days, so summing a series' points gives the rolling cost
// for that squad/agent — used by the dashboard squad tiles.
export function sumSeriesCost(series: UsageSeries | undefined): number {
  if (!series) return 0;
  return (series.points ?? []).reduce((acc, p) => acc + (p.cost ?? 0), 0);
}

function totalCostMap(series: UsageSeries[] | undefined): Map<string, number> {
  const map = new Map<string, number>();
  for (const s of series ?? []) map.set(s.id, sumSeriesCost(s));
  return map;
}

// costBySquad maps squad_id → total cost over the usage window (30 days).
export function costBySquad(usage: DashboardUsagePayload | null | undefined): Map<string, number> {
  return totalCostMap(usage?.by_squad);
}

// costByAgent maps agent_id → total cost over the usage window (30 days).
export function costByAgent(usage: DashboardUsagePayload | null | undefined): Map<string, number> {
  return totalCostMap(usage?.by_agent);
}
