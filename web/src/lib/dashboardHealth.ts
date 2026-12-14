// S-431 (ADR-0026): the dashboard's platform health — types for
// GET /dashboard/health and the pure helpers that turn it into the page's
// words. Everything here is plain language: no Kubernetes terms (pods,
// replicas, deployments) reach the screen.

import { plural } from "./format";

export type ServiceState = "healthy" | "degraded" | "down" | "stopped" | "unknown";

export type PlatformService = {
  id: string;
  /** A ServiceState value; an unknown value shows as "Unknown". */
  status: string;
  version?: string;
  copies_ready: number;
  copies_desired: number;
  up_since?: string;
  restarts: number;
  last_restart_at?: string;
};

export type DashboardError = {
  id: string;
  timestamp: string;
  action: string;
  squad_id?: string;
  squad_name?: string;
  resource_type?: string;
  resource_id?: string;
  agent_name?: string;
};

export type OwnBudget = {
  monthly_budget_usd: number | null;
  mtd_cost: number;
};

export type DashboardHealthPayload = {
  /** "all" or "personal"; other values read as "personal". */
  scope: string;
  checked_at?: string;
  services: PlatformService[];
  storage?: {
    database_bytes: number;
    memory_bytes: number;
    memories: number;
    memories_estimated: boolean;
  };
  users?: { total: number; active: number; window_minutes: number };
  attention: {
    access_requests: number;
    undelivered_messages?: number;
  };
  recent_errors: { window_hours: number; count: number; capped: boolean; items: DashboardError[] };
  budget?: OwnBudget | null;
};

// The services the chart can list, in plain words. An id the UI does not
// know still shows, under its id.
const SERVICE_TEXT: Record<string, { name: string; about: string }> = {
  "control-plane": { name: "Control plane", about: "API and scheduler" },
  "llm-gateway": { name: "LLM gateway", about: "Model calls and spend limits" },
  "tool-gateway": { name: "Tool gateway", about: "Agent tool calls and approvals" },
  browser: { name: "Browser service", about: "Web browsing for agents" },
  terminal: { name: "Terminal service", about: "Shell access to agent workspaces" },
  "memory-embedder": { name: "Memory embedder", about: "Search over agent memory" },
  operator: { name: "Platform operator", about: "Starts, stops and updates agents" },
};

export function serviceText(id: string): { name: string; about: string } {
  return SERVICE_TEXT[id] ?? { name: id, about: "" };
}

export type ServiceTone = "ok" | "warn" | "bad" | "muted";

// serviceState is the Status cell: a tone for the dot, the word, and a
// second line when not every copy is up ("1 of 2 copies up").
export function serviceState(svc: PlatformService): { tone: ServiceTone; label: string; detail: string } {
  const copyWord = svc.copies_desired === 1 ? "copy" : "copies";
  const copies = svc.copies_desired > 1 || svc.copies_ready < svc.copies_desired
    ? `${svc.copies_ready} of ${svc.copies_desired} ${copyWord} up`
    : "";
  switch (svc.status) {
    case "healthy":
      return { tone: "ok", label: "Healthy", detail: svc.copies_desired > 1 ? copies : "" };
    case "degraded":
      return { tone: "warn", label: "Degraded", detail: copies };
    case "down":
      return { tone: "bad", label: "Down", detail: copies };
    case "stopped":
      return { tone: "muted", label: "Stopped", detail: "Turned off" };
    default:
      return { tone: "muted", label: "Unknown", detail: "Status could not be read" };
  }
}

// Restarts within this long make the Up since cell an amber "Restarted".
const RECENT_RESTART_MS = 24 * 60 * 60 * 1000;

// serviceUptime is the "Up since" cell. A restart in the last day is shown
// instead of the uptime, in amber, with the restart count.
export function serviceUptime(svc: PlatformService, now: number): { text: string; recentRestart: boolean } {
  const last = svc.last_restart_at ? Date.parse(svc.last_restart_at) : NaN;
  if (Number.isFinite(last) && now - last < RECENT_RESTART_MS) {
    const times = svc.restarts > 1 ? ` · ${plural(svc.restarts, "restart")}` : "";
    return { text: `Restarted ${formatAgo(now - last)} ago${times}`, recentRestart: true };
  }
  const since = svc.up_since ? Date.parse(svc.up_since) : NaN;
  if (!Number.isFinite(since)) return { text: "—", recentRestart: false };
  return { text: formatSpan(now - since), recentRestart: false };
}

// formatSpan: "2 h 14 min", "6 days", "45 min", "under a minute".
export function formatSpan(ms: number): string {
  const min = Math.floor(Math.max(0, ms) / 60000);
  if (min < 1) return "under a minute";
  if (min < 60) return `${min} min`;
  const h = Math.floor(min / 60);
  if (h < 48) return min % 60 ? `${h} h ${min % 60} min` : `${h} h`;
  return plural(Math.floor(h / 24), "day");
}

// formatAgo: "12 min", "3 h", "2 days" (the caller adds "ago").
export function formatAgo(ms: number): string {
  const min = Math.floor(Math.max(0, ms) / 60000);
  if (min < 1) return "under a minute";
  if (min < 60) return `${min} min`;
  const h = Math.floor(min / 60);
  if (h < 48) return `${h} h`;
  return plural(Math.floor(h / 24), "day");
}

// servicesSummary: "6 of 7 healthy".
export function servicesSummary(services: readonly PlatformService[]): string {
  const healthy = services.filter((s) => s.status === "healthy").length;
  return `${healthy} of ${services.length} healthy`;
}

// formatBytes: binary units with one decimal from GB up ("1.2 GB", "412 MB").
export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 1024) return `${Math.max(0, Math.round(bytes || 0))} B`;
  const units = ["KB", "MB", "GB", "TB"];
  let value = bytes / 1024;
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024;
    unit++;
  }
  return `${unit >= 2 ? value.toFixed(1).replace(/\.0$/, "") : Math.round(value)} ${units[unit]}`;
}

// The audit actions /dashboard/health reports as errors, in plain words.
const ERROR_TEXT: Record<string, string> = {
  "llm.failure": "A model call failed",
  "llm.upstream_auth_alert": "A provider rejected its API key",
  "task.memory_persist_failed": "Memory could not be saved for a task",
  "task.tool_events_gap": "Some tool calls of a task were not recorded",
  "agent.create_rollback": "Creating an agent failed and was undone",
};

export function errorText(action: string): string {
  return ERROR_TEXT[action] ?? action;
}

// errorWhere is the Where cell: "agent · squad", or whichever is known.
export function errorWhere(err: DashboardError): string {
  return [err.agent_name, err.squad_name].filter(Boolean).join(" · ") || "—";
}

// errorSource is the Source chip.
export function errorSource(action: string): string {
  if (action.startsWith("llm.")) return "LLM gateway";
  if (action.startsWith("task.")) return "Task";
  if (action.startsWith("agent.")) return "Agent";
  return "Platform";
}

// monthPace projects month-to-date spend to the month's end at the current
// daily rate. Months and days are UTC, as the usage series and the
// server's month-to-date start are.
export function monthPace(mtd: number, today: Date): number {
  const day = today.getUTCDate();
  const daysInMonth = new Date(Date.UTC(today.getUTCFullYear(), today.getUTCMonth() + 1, 0)).getUTCDate();
  return day > 0 ? (mtd / day) * daysInMonth : mtd;
}

export type AttentionTile = {
  id: string;
  label: string;
  count: number;
  href: string;
  tone: "bad" | "warn";
};

export type AttentionInputs = {
  isAdmin: boolean;
  blockedTasks: number;
  agentsInError: number;
  health: DashboardHealthPayload | null;
  // Admins: users at or over 80% of their budget; members: 1 when their
  // own budget is, else 0.
  budgetsNearLimit: number;
};

// attentionTiles is the Needs attention row, in display order. Every
// tile shows, zero or not, so the row keeps its shape; the tone only
// colours a non-zero count.
export function attentionTiles(input: AttentionInputs): AttentionTile[] {
  const tiles: AttentionTile[] = [
    { id: "blocked", label: "Blocked tasks", count: input.blockedTasks, href: "/squads", tone: "bad" },
    { id: "agents-error", label: "Agents in error", count: input.agentsInError, href: "/agents?status=error", tone: "bad" },
    {
      id: "access",
      label: "Access requests waiting for you",
      count: input.health?.attention.access_requests ?? 0,
      href: "/settings?tab=permissions",
      tone: "warn",
    },
    {
      id: "budget",
      label: input.isAdmin ? "Users over 80% of their budget" : "Your budget is over 80% used",
      count: input.budgetsNearLimit,
      href: "/costs",
      tone: "warn",
    },
  ];
  if (input.isAdmin) {
    tiles.push({
      id: "undelivered",
      label: "Undelivered messages",
      count: input.health?.attention.undelivered_messages ?? 0,
      href: "/settings?tab=diagnostics",
      tone: "warn",
    });
  }
  return tiles;
}

// nearLimit: spend at or over 80% of a set monthly budget.
export function nearLimit(budget: { monthly_budget_usd: number | null; mtd_cost: number } | null | undefined): boolean {
  const limit = budget?.monthly_budget_usd;
  return !!limit && limit > 0 && budget.mtd_cost >= 0.8 * limit;
}

// blockedTaskCount sums the blocked tasks of every squad in scope (GET
// /dashboard's per-squad task counts).
export function blockedTaskCount(squads: readonly { task_counts?: Record<string, number> }[] | undefined): number {
  return (squads ?? []).reduce((n, s) => n + (s.task_counts?.blocked ?? 0), 0);
}
