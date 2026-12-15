// Skquad UI v2 — dashboard (S-116) pure logic.
// The page renders GET /api/v1/dashboard; every derived value lives here so
// it can be unit-tested without React.

import type { AgentRuntime, AgentTaskBrief, MeteringSummary } from "./api";
import { TEST_REASON_LABELS } from "./providerTest";
import { agentStatus } from "./status";

export type DashboardAgent = {
  id: string;
  squad_id: string;
  name: string;
  role?: string;
  reports_to_agent_id?: string;
  status: string;
  cost?: MeteringSummary | null;
  // S-242: model + current/last task for the reusable agent tile.
  model?: string;
  current_task?: AgentTaskBrief | null;
  last_task?: AgentTaskBrief | null;
  // S-473: whether the agent's pod is up; absent means show nothing.
  runtime?: AgentRuntime | null;
};

export type DashboardSquad = {
  id: string;
  name: string;
  status?: string;
  owner_id?: string;
  owner_name?: string;
  task_counts?: Record<string, number>;
  cost?: MeteringSummary | null;
  agents?: DashboardAgent[];
};

export type DashboardProvider = {
  id: string;
  name: string;
  kind?: string;
  base_url?: string;
  status: string;
  // S-429: online means the credential check passed (the provider
  // accepted its stored key), and health says why not when it did not:
  // connected, auth_failed, timeout, unreachable or provider_error. An
  // older control plane sends no health; online then only meant "answered".
  online: boolean;
  health?: string;
  latency_ms?: number;
  error?: string;
};

export type DashboardResource = {
  id: string;
  type: string;
  name: string;
  status: string;
};

export type DashboardPayload = {
  scope: string;
  squads: DashboardSquad[];
  providers: DashboardProvider[];
  resources: DashboardResource[];
};

export function taskCount(squad: DashboardSquad, status: string): number {
  return squad.task_counts?.[status] ?? 0;
}

// providerChip maps a provider to a chip. Lifecycle beats liveness: a
// deprecated provider renders "inactive", never a scary red offline.
export function providerChip(provider: DashboardProvider): { label: string; className: string } {
  if ((provider.status ?? "").toLowerCase() !== "active") {
    return { label: "inactive", className: "chip chip-paused" };
  }
  return provider.online
    ? { label: "online", className: "chip chip-running" }
    : { label: "offline", className: "chip chip-error" };
}

// providerStateLabel is the word a provider card shows for its state:
// "online", "inactive", the health check's reason ("Auth failed",
// "Unreachable", as Settings > AI Models labels them), or "offline" from
// an older control plane that sends no reason.
export function providerStateLabel(provider: DashboardProvider): string {
  const chip = providerChip(provider);
  if (chip.label !== "offline") return chip.label;
  const health = provider.health ?? "";
  return TEST_REASON_LABELS[health] ?? "offline";
}

export type DashboardTotals = {
  squads: number;
  tasks: number;
  agents: number;
  agentsRunning: number;
  agentsIdle: number;
  agentsError: number;
  totalCost: number;
  currency: string;
};

export function dashboardTotals(payload: DashboardPayload | null): DashboardTotals {
  const totals: DashboardTotals = {
    squads: 0,
    tasks: 0,
    agents: 0,
    agentsRunning: 0,
    agentsIdle: 0,
    agentsError: 0,
    totalCost: 0,
    currency: "USD",
  };
  if (!payload) {
    return totals;
  }
  totals.squads = payload.squads?.length ?? 0;
  for (const squad of payload.squads ?? []) {
    for (const count of Object.values(squad.task_counts ?? {})) totals.tasks += count;
    totals.totalCost += squad.cost?.cost ?? 0;
    if (squad.cost?.currency) {
      totals.currency = squad.cost.currency;
    }
    for (const agent of squad.agents ?? []) {
      totals.agents += 1;
      const status = agentStatus({ id: agent.id, squad_id: agent.squad_id, name: agent.name, status: agent.status });
      if (status === "error") totals.agentsError += 1;
      else if (status === "running") totals.agentsRunning += 1;
      else if (status === "idle") totals.agentsIdle += 1;
    }
  }
  return totals;
}

// ---------------------------------------------------------------------------
// S-399: the dashboard Cost card's date range. Days are UTC calendar days,
// the same buckets the control plane meters in.
// ---------------------------------------------------------------------------

export type CostRangePreset = "this-month" | "last-month" | "last-30" | "year" | "custom";

export const COST_RANGE_PRESETS: { id: CostRangePreset; label: string }[] = [
  { id: "this-month", label: "This month" },
  { id: "last-month", label: "Last month" },
  { id: "last-30", label: "Last 30 days" },
  { id: "year", label: "Year to date" },
  { id: "custom", label: "Custom range" },
];

const isoDay = (d: Date) => d.toISOString().slice(0, 10);
const utcDay = (y: number, m: number, d: number) => new Date(Date.UTC(y, m, d));

// costRangeFor turns a preset into an inclusive from/to (YYYY-MM-DD). The
// current month runs to its last day, matching the server's default.
export function costRangeFor(preset: Exclude<CostRangePreset, "custom">, today: Date): { from: string; to: string } {
  const y = today.getUTCFullYear();
  const m = today.getUTCMonth();
  const d = today.getUTCDate();
  switch (preset) {
    case "last-month":
      return { from: isoDay(utcDay(y, m - 1, 1)), to: isoDay(utcDay(y, m, 0)) };
    case "last-30":
      return { from: isoDay(utcDay(y, m, d - 29)), to: isoDay(utcDay(y, m, d)) };
    case "year":
      return { from: isoDay(utcDay(y, 0, 1)), to: isoDay(utcDay(y, m, d)) };
    default:
      return { from: isoDay(utcDay(y, m, 1)), to: isoDay(utcDay(y, m + 1, 0)) };
  }
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

// formatCostRange: "1–31 Dec 2026", "1 Nov – 13 Dec 2026",
// "1 Dec 2025 – 13 Jan 2026". Unparseable input comes back as given.
export function formatCostRange(from: string, to: string): string {
  const parse = (s: string) => {
    const [y, m, d] = s.split("-").map(Number);
    return Number.isInteger(y) && m >= 1 && m <= 12 && d >= 1 ? { y, m: MONTHS[m - 1], d } : null;
  };
  const a = parse(from);
  const b = parse(to);
  if (!a || !b) return `${from} – ${to}`;
  if (a.y !== b.y) return `${a.d} ${a.m} ${a.y} – ${b.d} ${b.m} ${b.y}`;
  if (a.m !== b.m) return `${a.d} ${a.m} – ${b.d} ${b.m} ${b.y}`;
  if (a.d === b.d) return `${a.d} ${a.m} ${a.y}`;
  return `${a.d} – ${b.d} ${a.m} ${a.y}`;
}

// formatCostRangeShort is the Cost card's corner label (S-416): the range
// without its year when both ends fall in the same year, "1 – 31 Dec".
// rangeCaption (S-426): a short label for a figure over from..to, the
// month alone ("Nov") for a whole calendar month, else the short range
// ("1 – 13 Dec").
export function rangeCaption(from: string, to: string): string {
  const [y, m, d] = from.split("-").map(Number);
  const last = new Date(Date.UTC(y, m, 0)).getUTCDate();
  const wholeMonth = d === 1 && to === `${from.slice(0, 8)}${String(last).padStart(2, "0")}`;
  if (wholeMonth && m >= 1 && m <= 12) {
    return new Date(Date.UTC(y, m - 1, 1)).toLocaleString("en-GB", { month: "short", timeZone: "UTC" });
  }
  return formatCostRangeShort(from, to);
}

export function formatCostRangeShort(from: string, to: string): string {
  const full = formatCostRange(from, to);
  const year = from.slice(0, 4);
  return year.length === 4 && to.startsWith(year) && full.endsWith(` ${year}`) ? full.slice(0, -5) : full;
}
