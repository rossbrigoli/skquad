import { describe, expect, it } from "vitest";
import type { DashboardPayload } from "./dashboard";
import {
  seriesTotalCost,
  activityBars,
  agentBucket,
  agentCardFigures,
  agentInitials,
  buildAgentDirectory,
  costCaption,
  monthToDateCost,
  seriesById,
  squadSummary,
} from "./directory";
import type { DashboardUsagePayload, UsageSeries } from "./usage";

const pt = (day: string, tokens: number, cost: number) => ({ day, input_tokens: tokens, output_tokens: 0, tokens, cost });

const dashboard: DashboardPayload = {
  scope: "owned",
  providers: [],
  resources: [],
  squads: [
    {
      id: "s2",
      name: "Research",
      owner_name: "Ross",
      agents: [
        { id: "a4", squad_id: "s2", name: "scout", role: "Market research", status: "busy", model: "opus" },
      ],
    },
    {
      id: "s1",
      name: "Platform",
      owner_name: "Ross",
      agents: [
        { id: "a2", squad_id: "s1", name: "reviewer", role: "Pull request review", status: "idle", model: "sonnet" },
        { id: "a1", squad_id: "s1", name: "builder", role: "Release builds", status: "busy", model: "opus" },
        { id: "a3", squad_id: "s1", name: "doctor", role: "CI triage", status: "failed", model: "haiku" },
        { id: "a5", squad_id: "s1", name: "sleeper", status: "paused" },
      ],
    },
    { id: "s3", name: "Empty", agents: [] },
  ],
};

describe("agentBucket", () => {
  it("folds every status into running, idle or error", () => {
    expect(agentBucket({ id: "x", squad_id: "s", name: "n", status: "busy" })).toBe("running");
    expect(agentBucket({ id: "x", squad_id: "s", name: "n", status: "failed" })).toBe("error");
    expect(agentBucket({ id: "x", squad_id: "s", name: "n", status: "error" })).toBe("error");
    expect(agentBucket({ id: "x", squad_id: "s", name: "n", status: "paused" })).toBe("idle");
    expect(agentBucket({ id: "x", squad_id: "s", name: "n", status: "blocked" })).toBe("idle");
    expect(agentBucket({ id: "x", squad_id: "s", name: "n", status: "" })).toBe("idle");
  });
});

describe("agentInitials", () => {
  it("takes the first letters of the first two words", () => {
    expect(agentInitials("release-manager")).toBe("RM");
    expect(agentInitials("qa bot 2")).toBe("QB");
    expect(agentInitials("data_steward")).toBe("DS");
  });

  it("takes two letters of a single word and copes with blanks", () => {
    expect(agentInitials("Atlas")).toBe("AT");
    expect(agentInitials("x")).toBe("X");
    expect(agentInitials("  ")).toBe("?");
  });
});

describe("monthToDateCost and costCaption", () => {
  const series: UsageSeries = {
    id: "a1",
    name: "builder",
    points: [pt("2026-11-29", 5, 4), pt("2026-12-01", 5, 1.25), pt("2026-12-13", 5, 0.5)],
  };

  it("sums only the days from the month start", () => {
    expect(monthToDateCost(series, "2026-12-01")).toBeCloseTo(1.75);
  });

  it("sums the whole window without a month start, and 0 without a series", () => {
    expect(monthToDateCost(series, undefined)).toBeCloseTo(5.75);
    expect(monthToDateCost(undefined, "2026-12-01")).toBe(0);
  });

  it("captions the figure with the month", () => {
    expect(costCaption("2026-12-01")).toBe("Dec");
    expect(costCaption("2027-01-01")).toBe("Jan");
    expect(costCaption(undefined)).toBe("Cost");
    expect(costCaption("garbage")).toBe("Cost");
  });
});

describe("activityBars", () => {
  const days = Array.from({ length: 30 }, (_, i) => `2026-11-${String(i + 1).padStart(2, "0")}`);

  it("returns the last n days oldest first, zero where there was no usage", () => {
    const series: UsageSeries = { id: "a", name: "a", points: [pt("2026-11-30", 40, 0), pt("2026-11-17", 10, 0)] };
    const bars = activityBars(series, days, 14);
    expect(bars).toHaveLength(14);
    expect(bars[0]).toEqual({ day: "2026-11-17", value: 10 });
    expect(bars[13]).toEqual({ day: "2026-11-30", value: 40 });
    expect(bars.filter((b) => b.value > 0)).toHaveLength(2);
  });

  it("pads a short window with quiet days and handles a missing series", () => {
    const bars = activityBars(undefined, ["2026-12-01", "2026-12-02"], 5);
    expect(bars.map((b) => b.day)).toEqual(["pad-0", "pad-1", "pad-2", "2026-12-01", "2026-12-02"]);
    expect(bars.every((b) => b.value === 0)).toBe(true);
  });
});

describe("buildAgentDirectory", () => {
  it("groups agents by squad, both alphabetical, and leaves out empty squads", () => {
    const dir = buildAgentDirectory(dashboard, { query: "", bucket: "all", squadId: "" });
    expect(dir.groups.map((g) => g.squad.name)).toEqual(["Platform", "Research"]);
    expect(dir.groups[0].agents.map((a) => a.name)).toEqual(["builder", "doctor", "reviewer", "sleeper"]);
    expect(dir.shown).toBe(5);
    expect(dir.counts).toEqual({ all: 5, running: 2, idle: 2, error: 1 });
  });

  it("filters by status but counts every bucket for the current search", () => {
    const dir = buildAgentDirectory(dashboard, { query: "", bucket: "running", squadId: "" });
    expect(dir.groups.flatMap((g) => g.agents.map((a) => a.id))).toEqual(["a1", "a4"]);
    expect(dir.counts.all).toBe(5);
    expect(dir.shown).toBe(2);
  });

  it("searches name, role and model, ignoring case and padding", () => {
    expect(
      buildAgentDirectory(dashboard, { query: "  OPUS ", bucket: "all", squadId: "" }).groups.flatMap((g) =>
        g.agents.map((a) => a.id),
      ),
    ).toEqual(["a1", "a4"]);
    const byRole = buildAgentDirectory(dashboard, { query: "triage", bucket: "all", squadId: "" });
    expect(byRole.counts).toEqual({ all: 1, running: 0, idle: 0, error: 1 });
  });

  it("limits to one squad", () => {
    const dir = buildAgentDirectory(dashboard, { query: "", bucket: "all", squadId: "s2" });
    expect(dir.groups.map((g) => g.squad.id)).toEqual(["s2"]);
    expect(dir.counts.all).toBe(1);
  });

  it("copes with no payload", () => {
    expect(buildAgentDirectory(null, { query: "", bucket: "all", squadId: "" })).toEqual({
      counts: { all: 0, running: 0, idle: 0, error: 0 },
      groups: [],
      shown: 0,
    });
  });
});

describe("squadSummary", () => {
  it("counts agents per bucket with running, idle, error dots in that order", () => {
    const summary = squadSummary(dashboard.squads[1]);
    expect(summary).toMatchObject({ agents: 4, running: 1, idle: 2, error: 1 });
    expect(summary.dots).toEqual(["running", "idle", "idle", "error"]);
    expect(summary.label).toBe("1 running, 2 idle, 1 in error");
  });

  it("describes an empty or unknown squad", () => {
    expect(squadSummary(undefined)).toMatchObject({ agents: 0, dots: [], label: "No agents" });
  });
});

describe("agentCardFigures", () => {
  it("looks up the agent's month-to-date cost and activity", () => {
    const usage = {
      mtd_start: "2026-12-01",
      days: ["2026-11-30", "2026-12-01"],
      by_agent: [{ id: "a1", name: "builder", points: [pt("2026-11-30", 3, 2), pt("2026-12-01", 7, 0.5)] }],
    } as unknown as DashboardUsagePayload;
    const index = seriesById(usage.by_agent);
    const figures = agentCardFigures("a1", usage, index);
    expect(figures.cost).toBeCloseTo(0.5);
    expect(figures.bars.slice(-2)).toEqual([
      { day: "2026-11-30", value: 3 },
      { day: "2026-12-01", value: 7 },
    ]);
    expect(agentCardFigures("nobody", usage, index).cost).toBe(0);
    expect(agentCardFigures("a1", null, index).bars.every((b) => b.value === 0)).toBe(true);
  });
});

describe("seriesTotalCost (S-426)", () => {
  it("adds every point's cost, zero without a series", () => {
    expect(seriesTotalCost(undefined)).toBe(0);
    expect(
      seriesTotalCost({
        id: "a",
        name: "A",
        points: [
          { day: "2026-11-01", input_tokens: 0, output_tokens: 0, tokens: 0, cost: 0.25 },
          { day: "2026-12-01", input_tokens: 0, output_tokens: 0, tokens: 0, cost: 0.5 },
        ],
      }),
    ).toBe(0.75);
  });
});
