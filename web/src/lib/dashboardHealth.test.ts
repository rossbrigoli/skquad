// S-431 (ADR-0026): the platform health helpers.
import { describe, expect, it } from "vitest";
import {
  attentionTiles,
  blockedTaskCount,
  errorSource,
  errorText,
  errorWhere,
  formatAgo,
  formatBytes,
  formatSpan,
  monthPace,
  nearLimit,
  serviceState,
  serviceText,
  serviceUptime,
  servicesSummary,
  type PlatformService,
} from "./dashboardHealth";

const svc = (over: Partial<PlatformService>): PlatformService => ({
  id: "control-plane",
  status: "healthy",
  copies_ready: 1,
  copies_desired: 1,
  restarts: 0,
  ...over,
});

describe("serviceState", () => {
  it("names every status in plain words", () => {
    expect(serviceState(svc({}))).toEqual({ tone: "ok", label: "Healthy", detail: "" });
    expect(serviceState(svc({ copies_ready: 2, copies_desired: 2 }))).toEqual({ tone: "ok", label: "Healthy", detail: "2 of 2 copies up" });
    expect(serviceState(svc({ status: "degraded", copies_ready: 1, copies_desired: 3 })).detail).toBe("1 of 3 copies up");
    expect(serviceState(svc({ status: "down", copies_ready: 0 }))).toEqual({ tone: "bad", label: "Down", detail: "0 of 1 copy up" });
    expect(serviceState(svc({ status: "stopped", copies_desired: 0, copies_ready: 0 }))).toEqual({ tone: "muted", label: "Stopped", detail: "Turned off" });
    expect(serviceState(svc({ status: "unknown" })).label).toBe("Unknown");
    expect(serviceState(svc({ status: "something-new" })).detail).toBe("Status could not be read");
  });
});

describe("serviceUptime", () => {
  const now = Date.parse("2026-12-14T12:00:00Z");
  it("shows how long the service has been up", () => {
    expect(serviceUptime(svc({ up_since: "2026-12-14T09:46:00Z" }), now)).toEqual({ text: "2 h 14 min", recentRestart: false });
    expect(serviceUptime(svc({ up_since: "2026-12-08T12:00:00Z" }), now).text).toBe("6 days");
    expect(serviceUptime(svc({}), now).text).toBe("—");
  });
  it("a restart in the last day replaces the uptime", () => {
    expect(serviceUptime(svc({ restarts: 1, last_restart_at: "2026-12-14T11:20:00Z", up_since: "2026-12-14T11:20:00Z" }), now))
      .toEqual({ text: "Restarted 40 min ago", recentRestart: true });
    expect(serviceUptime(svc({ restarts: 4, last_restart_at: "2026-12-14T09:00:00Z" }), now).text).toBe("Restarted 3 h ago · 4 restarts");
    expect(serviceUptime(svc({ restarts: 4, last_restart_at: "2026-12-12T09:00:00Z", up_since: "2026-12-12T09:00:00Z" }), now))
      .toEqual({ text: "2 days", recentRestart: false });
  });
});

describe("formatting", () => {
  it("spans and ages", () => {
    expect(formatSpan(30_000)).toBe("under a minute");
    expect(formatSpan(45 * 60_000)).toBe("45 min");
    expect(formatSpan(3 * 3600_000)).toBe("3 h");
    expect(formatSpan(47 * 3600_000 + 5 * 60_000)).toBe("47 h 5 min");
    expect(formatAgo(26 * 3600_000)).toBe("26 h");
    expect(formatAgo(72 * 3600_000)).toBe("3 days");
  });

  it("bytes", () => {
    expect(formatBytes(512)).toBe("512 B");
    expect(formatBytes(2048)).toBe("2 KB");
    expect(formatBytes(412 * 1024 ** 2)).toBe("412 MB");
    expect(formatBytes(1.24 * 1024 ** 3)).toBe("1.2 GB");
    expect(formatBytes(2 * 1024 ** 3)).toBe("2 GB");
    expect(formatBytes(Number.NaN)).toBe("0 B");
  });

  it("service names, summaries and unknown ids", () => {
    expect(serviceText("operator")).toEqual({ name: "Platform operator", about: "Starts, stops and updates agents" });
    expect(serviceText("new-thing")).toEqual({ name: "new-thing", about: "" });
    expect(servicesSummary([svc({}), svc({ status: "down" })])).toBe("1 of 2 healthy");
  });

  it("errors in plain words", () => {
    expect(errorText("task.tool_events_gap")).toBe("Some tool calls of a task were not recorded");
    expect(errorText("odd.action")).toBe("odd.action");
    expect(errorWhere({ id: "e", timestamp: "", action: "x", agent_name: "coder", squad_name: "Alpha" })).toBe("coder · Alpha");
    expect(errorWhere({ id: "e", timestamp: "", action: "x" })).toBe("—");
    expect(errorSource("llm.failure")).toBe("LLM gateway");
    expect(errorSource("agent.create_rollback")).toBe("Agent");
    expect(errorSource("task.memory_persist_failed")).toBe("Task");
  });
});

describe("budgets and pace", () => {
  it("projects month-to-date spend to the month's end (UTC days)", () => {
    expect(monthPace(140, new Date("2026-12-14T23:30:00Z"))).toBeCloseTo(310);
    expect(monthPace(30, new Date("2026-02-15T00:00:00Z"))).toBeCloseTo(56);
  });

  it("near the limit is 80% of a set budget", () => {
    expect(nearLimit({ monthly_budget_usd: 10, mtd_cost: 8 })).toBe(true);
    expect(nearLimit({ monthly_budget_usd: 10, mtd_cost: 7.99 })).toBe(false);
    expect(nearLimit({ monthly_budget_usd: null, mtd_cost: 100 })).toBe(false);
    expect(nearLimit(null)).toBe(false);
  });
});

describe("attentionTiles", () => {
  it("members get four tiles, admins also undelivered messages", () => {
    const base = { blockedTasks: 0, agentsInError: 0, health: null, budgetsNearLimit: 0 };
    expect(attentionTiles({ ...base, isAdmin: false }).map((t) => t.id)).toEqual(["blocked", "agents-error", "access", "budget"]);
    expect(attentionTiles({ ...base, isAdmin: true }).map((t) => t.id)).toEqual(["blocked", "agents-error", "access", "budget", "undelivered"]);
  });

  it("counts blocked tasks across squads", () => {
    expect(blockedTaskCount([{ task_counts: { blocked: 2, todo: 1 } }, { task_counts: {} }, {}])).toBe(2);
    expect(blockedTaskCount(undefined)).toBe(0);
  });
});
