import { describe, expect, it } from "vitest";
import {
  rangeCaption,
  costRangeFor,
  dashboardTotals,
  formatCostRange,
  formatCostRangeShort,
  providerChip,
  providerStateLabel,
  taskCount,
  type DashboardPayload,
  type DashboardProvider,
} from "./dashboard";

function payload(overrides: Partial<DashboardPayload> = {}): DashboardPayload {
  return { scope: "personal", squads: [], providers: [], resources: [], ...overrides };
}

describe("taskCount", () => {
  it("reads counts by status and defaults to 0", () => {
    const squad = { id: "s1", name: "A", task_counts: { todo: 3, "in-progress": 2 } };
    expect(taskCount(squad, "todo")).toBe(3);
    expect(taskCount(squad, "in-progress")).toBe(2);
    expect(taskCount(squad, "done")).toBe(0);
    expect(taskCount({ id: "s2", name: "B" }, "todo")).toBe(0);
  });
});

describe("providerChip", () => {
  const base: DashboardProvider = { id: "p1", name: "P", status: "active", online: true };

  it("shows online for reachable active providers", () => {
    expect(providerChip(base)).toEqual({ label: "online", className: "chip chip-running" });
  });

  it("shows offline for unreachable active providers", () => {
    expect(providerChip({ ...base, online: false })).toEqual({ label: "offline", className: "chip chip-error" });
  });

  it("shows inactive (not offline) for deprecated providers", () => {
    expect(providerChip({ ...base, status: "deprecated", online: false })).toEqual({
      label: "inactive",
      className: "chip chip-paused",
    });
  });
});

describe("dashboardTotals", () => {
  it("handles null payload", () => {
    expect(dashboardTotals(null)).toEqual({
      squads: 0,
      tasks: 0,
      agents: 0,
      agentsRunning: 0,
      agentsIdle: 0,
      agentsError: 0,
      totalCost: 0,
      currency: "USD",
    });
  });

  it("aggregates squads, agent states and cost", () => {
    const totals = dashboardTotals(
      payload({
        squads: [
          {
            id: "s1",
            name: "Alpha",
            cost: { cost: 0.01, currency: "USD", input_tokens: 10, output_tokens: 2 },
            agents: [
              { id: "a1", squad_id: "s1", name: "busy bot", status: "busy" },
              { id: "a2", squad_id: "s1", name: "broken bot", status: "error" },
              { id: "a3", squad_id: "s1", name: "sleepy bot", status: "idle" },
            ],
          },
          {
            id: "s2",
            name: "Beta",
            cost: { cost: 0.002, currency: "USD" },
            agents: [{ id: "a4", squad_id: "s2", name: "paused bot", status: "paused" }],
          },
        ],
      }),
    );
    expect(totals.squads).toBe(2);
    expect(totals.agents).toBe(4);
    expect(totals.agentsRunning).toBe(1);
    expect(totals.agentsError).toBe(1);
    expect(totals.agentsIdle).toBe(1);
    expect(totals.totalCost).toBeCloseTo(0.012, 10);
    expect(totals.currency).toBe("USD");
  });

  it("counts tasks across squads and keeps paused and blocked agents out of idle", () => {
    const totals = dashboardTotals(payload({ squads: [
      { id: "a", name: "Alpha", task_counts: { done: 2, todo: 3 }, agents: [
        { id: "ag1", squad_id: "a", name: "waiting", status: "blocked" },
        { id: "ag2", squad_id: "a", name: "paused", status: "paused" },
      ] },
      { id: "b", name: "Beta", task_counts: { blocked: 1 } },
    ] }));
    expect(totals.tasks).toBe(6);
    expect(totals.agents).toBe(2);
    expect(totals.agentsIdle).toBe(0);
  });
});

describe("S-399 cost range", () => {
  const today = new Date(Date.UTC(2026, 11, 13, 22, 0));

  it("maps presets to inclusive UTC day ranges", () => {
    expect(costRangeFor("this-month", today)).toEqual({ from: "2026-12-01", to: "2026-12-31" });
    expect(costRangeFor("last-month", today)).toEqual({ from: "2026-11-01", to: "2026-11-30" });
    expect(costRangeFor("last-30", today)).toEqual({ from: "2026-11-14", to: "2026-12-13" });
    expect(costRangeFor("year", today)).toEqual({ from: "2026-01-01", to: "2026-12-13" });
    expect(costRangeFor("last-month", new Date(Date.UTC(2027, 0, 5)))).toEqual({ from: "2026-12-01", to: "2026-12-31" });
  });

  it("formats ranges compactly", () => {
    expect(formatCostRange("2026-12-01", "2026-12-31")).toBe("1 – 31 Dec 2026");
    expect(formatCostRange("2026-11-14", "2026-12-13")).toBe("14 Nov – 13 Dec 2026");
    expect(formatCostRange("2025-12-01", "2026-01-13")).toBe("1 Dec 2025 – 13 Jan 2026");
    expect(formatCostRange("2026-12-13", "2026-12-13")).toBe("13 Dec 2026");
    expect(formatCostRange("bad", "2026-12-13")).toBe("bad – 2026-12-13");
  });

  it("S-416: the short label drops the year inside one year", () => {
    expect(formatCostRangeShort("2026-12-01", "2026-12-31")).toBe("1 – 31 Dec");
    expect(formatCostRangeShort("2026-11-14", "2026-12-13")).toBe("14 Nov – 13 Dec");
    expect(formatCostRangeShort("2026-12-13", "2026-12-13")).toBe("13 Dec");
    expect(formatCostRangeShort("2025-12-01", "2026-01-13")).toBe("1 Dec 2025 – 13 Jan 2026");
  });
});

describe("rangeCaption (S-426)", () => {
  it("names a whole calendar month, else the short range", () => {
    expect(rangeCaption("2026-11-01", "2026-11-30")).toBe("Nov");
    expect(rangeCaption("2026-02-01", "2026-02-28")).toBe("Feb");
    expect(rangeCaption("2026-12-01", "2026-12-13")).toBe("1 – 13 Dec");
    expect(rangeCaption("2026-11-14", "2026-12-13")).toBe("14 Nov – 13 Dec");
  });
});

describe("providerStateLabel (S-429)", () => {
  const base = { id: "p", name: "P", status: "active", online: true };
  it("names the health check's reason when a provider is not healthy", () => {
    expect(providerStateLabel(base)).toBe("online");
    expect(providerStateLabel({ ...base, online: false, health: "auth_failed" })).toBe("Auth failed");
    expect(providerStateLabel({ ...base, online: false, health: "provider_error" })).toBe("Provider error");
  });
  it("falls back to offline without a reason, and lifecycle still wins", () => {
    expect(providerStateLabel({ ...base, online: false })).toBe("offline");
    expect(providerStateLabel({ ...base, online: false, health: "something_new" })).toBe("offline");
    expect(providerStateLabel({ ...base, status: "deprecated", online: false, health: "auth_failed" })).toBe("inactive");
  });
});
