// Skquad UI v3 (S-397): agent and squad directory logic.
// Pure helpers behind the Agents directory, the Squads cards and the shared
// agent card, so the filtering and figures are unit-testable without React.
// Every list comes from GET /dashboard (already scoped: admins see every
// squad, other users their own plus granted squads) and every figure from
// GET /dashboard/usage.

import type { DashboardAgent, DashboardPayload, DashboardSquad } from "./dashboard";
import { agentStatus } from "./status";
import type { DashboardUsagePayload, UsageSeries } from "./usage";

// The directory filters on three buckets; every other status (paused,
// stopped, …) counts as idle, exactly like the dashboard totals.
export type AgentBucket = "running" | "idle" | "error";
export type AgentBucketFilter = "all" | AgentBucket;

export function agentBucket(agent: Pick<DashboardAgent, "id" | "squad_id" | "name" | "status">): AgentBucket {
  const status = agentStatus({ id: agent.id, squad_id: agent.squad_id, name: agent.name, status: agent.status });
  if (status === "error") return "error";
  if (status === "running") return "running";
  return "idle";
}

// agentInitials: two letters for the card avatar. "release-manager" → "RM",
// "Atlas" → "AT", "qa bot 2" → "QB".
export function agentInitials(name: string): string {
  const parts = (name ?? "").trim().split(/[\s_\-.]+/).filter(Boolean);
  if (parts.length === 0) return "?";
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase();
  return (parts[0][0] + parts[1][0]).toUpperCase();
}

// monthToDateCost sums a series from the first day of the month (the
// server's mtd_start, "YYYY-MM-DD") onwards. Days compare as strings.
export function monthToDateCost(series: UsageSeries | undefined, mtdStart: string | undefined): number {
  if (!series) return 0;
  return (series.points ?? []).reduce((acc, p) => (!mtdStart || p.day >= mtdStart ? acc + (p.cost ?? 0) : acc), 0);
}

// seriesTotalCost (S-426): the cost over a series' whole window, which on
// the dashboard is the header's date range.
export function seriesTotalCost(series: UsageSeries | undefined): number {
  return (series?.points ?? []).reduce((acc, p) => acc + (p.cost ?? 0), 0);
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

// costCaption labels a month-to-date figure with its month, "Dec" (S-416:
// the month alone, as on the design canvas). Falls back to "Cost" when the
// server sent no month start.
export function costCaption(mtdStart: string | undefined): string {
  const month = Number.parseInt((mtdStart ?? "").slice(5, 7), 10);
  return month >= 1 && month <= 12 ? MONTHS[month - 1] : "Cost";
}

// activityBars: the agent's daily token volume over the last `n` days of
// the usage window, oldest first; days without usage are 0. When the window
// is shorter than `n`, the missing leading days are padded as quiet days.
export type ActivityBar = { readonly day: string; readonly value: number };

export function activityBars(series: UsageSeries | undefined, days: readonly string[], n = 14): ActivityBar[] {
  const byDay = new Map<string, number>();
  for (const p of series?.points ?? []) byDay.set(p.day, (byDay.get(p.day) ?? 0) + (p.tokens ?? 0));
  const window = days.slice(-n);
  const padding = Array.from({ length: n - window.length }, (_, i) => ({ day: `pad-${i}`, value: 0 }));
  return [...padding, ...window.map((day) => ({ day, value: byDay.get(day) ?? 0 }))];
}

export type AgentDirectoryFilter = {
  readonly query: string;
  readonly bucket: AgentBucketFilter;
  readonly squadId: string;
};

export type AgentDirectoryGroup = {
  readonly squad: DashboardSquad;
  readonly agents: DashboardAgent[];
};

export type AgentDirectory = {
  // Agents matching the query and squad filters, per bucket ("all" is the
  // sum), so the status filter can show its counts before it is applied.
  readonly counts: Record<AgentBucketFilter, number>;
  readonly groups: AgentDirectoryGroup[];
  readonly shown: number;
};

function matchesQuery(agent: DashboardAgent, query: string): boolean {
  if (!query) return true;
  return [agent.name, agent.role, agent.model].some((field) => (field ?? "").toLowerCase().includes(query));
}

// buildAgentDirectory groups the visible agents by squad (squads and agents
// alphabetical, squads with no matching agent left out) and counts them per
// status bucket.
export function buildAgentDirectory(
  dashboard: DashboardPayload | null | undefined,
  filter: AgentDirectoryFilter,
): AgentDirectory {
  const query = filter.query.trim().toLowerCase();
  const counts: Record<AgentBucketFilter, number> = { all: 0, running: 0, idle: 0, error: 0 };
  const groups: AgentDirectoryGroup[] = [];
  let shown = 0;
  const squads = [...(dashboard?.squads ?? [])].sort((a, b) => a.name.localeCompare(b.name));
  for (const squad of squads) {
    if (filter.squadId && squad.id !== filter.squadId) continue;
    const agents: DashboardAgent[] = [];
    for (const agent of squad.agents ?? []) {
      if (!matchesQuery(agent, query)) continue;
      const bucket = agentBucket(agent);
      counts.all += 1;
      counts[bucket] += 1;
      if (filter.bucket === "all" || filter.bucket === bucket) agents.push(agent);
    }
    if (agents.length === 0) continue;
    agents.sort((a, b) => a.name.localeCompare(b.name));
    shown += agents.length;
    groups.push({ squad, agents });
  }
  return { counts, groups, shown };
}

export type SquadSummary = {
  readonly agents: number;
  readonly running: number;
  readonly idle: number;
  readonly error: number;
  // One entry per agent, running first, then idle, then error: drawn as the
  // status dots on the squad card.
  readonly dots: AgentBucket[];
  readonly label: string;
};

export function squadSummary(squad: DashboardSquad | undefined): SquadSummary {
  const tally = { running: 0, idle: 0, error: 0 };
  for (const agent of squad?.agents ?? []) tally[agentBucket(agent)] += 1;
  const agents = tally.running + tally.idle + tally.error;
  const dots: AgentBucket[] = [
    ...Array<AgentBucket>(tally.running).fill("running"),
    ...Array<AgentBucket>(tally.idle).fill("idle"),
    ...Array<AgentBucket>(tally.error).fill("error"),
  ];
  const parts = [
    tally.running ? `${tally.running} running` : "",
    tally.idle ? `${tally.idle} idle` : "",
    tally.error ? `${tally.error} in error` : "",
  ].filter(Boolean);
  return { agents, ...tally, dots, label: parts.length ? parts.join(", ") : "No agents" };
}

// seriesById indexes a usage series list for card lookups.
export function seriesById(series: readonly UsageSeries[] | undefined): Map<string, UsageSeries> {
  return new Map((series ?? []).map((s) => [s.id, s]));
}

// agentCardFigures: the cost and activity a card shows for one agent.
export function agentCardFigures(
  agentId: string,
  usage: DashboardUsagePayload | null | undefined,
  index: ReadonlyMap<string, UsageSeries>,
): { cost: number; bars: ActivityBar[] } {
  const series = index.get(agentId);
  return { cost: monthToDateCost(series, usage?.mtd_start), bars: activityBars(series, usage?.days ?? []) };
}
