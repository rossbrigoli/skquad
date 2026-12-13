// S-190: usage chart model tests.

import { describe, expect, it } from "vitest";

import {
  buildStackedChart,
  formatDayLabel,
  seriesColor,
  OTHER_COLOR,
  SERIES_SLOTS,
  pointValue,
  providerUsageMap,
  sumSeriesCost,
  type UsagePoint,
  type UsageSeries,
} from "./usage";

function point(day: string, tokens: number, cost: number): UsagePoint {
  return { day, input_tokens: Math.round(tokens * 0.8), output_tokens: Math.round(tokens * 0.2), tokens, cost };
}

function series(id: string, name: string, points: UsagePoint[]): UsageSeries {
  return { id, name, points };
}

describe("seriesColor", () => {
  it("maps slots to the theme series tokens", () => {
    expect(seriesColor(0)).toBe("var(--series-1)");
    expect(seriesColor(7)).toBe("var(--series-8)");
  });
});

describe("pointValue", () => {
  it("selects tokens or cost by mode", () => {
    const p = point("2026-10-01", 100, 0.5);
    expect(pointValue(p, "tokens")).toBe(100);
    expect(pointValue(p, "cost")).toBe(0.5);
  });
  it("treats missing points as zero", () => {
    expect(pointValue(undefined, "tokens")).toBe(0);
    expect(pointValue(undefined, "cost")).toBe(0);
  });
});

describe("buildStackedChart", () => {
  const days = ["2026-09-30", "2026-10-01", "2026-10-02"];
  const alpha = series("a", "Alpha", [point(days[0], 10, 0.1), point(days[1], 30, 0.3)]);
  const beta = series("b", "Beta", [point(days[1], 20, 0.2), point(days[2], 5, 0.05)]);

  it("stacks segments with running offsets in token mode", () => {
    const model = buildStackedChart(days, [alpha, beta], "tokens");
    expect(model.columns).toHaveLength(3);
    expect(model.maxTotal).toBe(50);
    expect(model.hasData).toBe(true);

    const mid = model.columns[1];
    expect(mid.total).toBe(50);
    expect(mid.segments).toHaveLength(2);
    expect(mid.segments[0]).toMatchObject({ name: "Alpha", value: 30, offset: 0 });
    expect(mid.segments[1]).toMatchObject({ name: "Beta", value: 20, offset: 30 });
  });

  it("switches to dollar values in cost mode", () => {
    const model = buildStackedChart(days, [alpha, beta], "cost");
    expect(model.maxTotal).toBeCloseTo(0.5, 10);
    expect(model.columns[1].segments[0].value).toBeCloseTo(0.3, 10);
  });

  it("zero-fills days with no data and keeps legend stable", () => {
    const model = buildStackedChart(days, [alpha, beta], "tokens");
    expect(model.columns[2].segments).toHaveLength(1); // only Beta
    expect(model.legend).toEqual([
      { name: "Alpha", color: seriesColor(0), total: 40 },
      { name: "Beta", color: seriesColor(1), total: 25 },
    ]);
  });

  it("S-399: lists series with nothing in the window as idle, not in the legend", () => {
    const quiet = series("q", "Quiet", [point(days[0], 0, 0)]);
    const model = buildStackedChart(days, [alpha, quiet, beta], "tokens");
    expect(model.legend.map((l) => l.name)).toEqual(["Alpha", "Beta"]);
    expect(model.legend[1].color).toBe(seriesColor(1));
    expect(model.idle).toEqual(["Quiet"]);
  });

  it("S-400: all lists every series by total with its drawn colour", () => {
    const quiet = series("q", "Quiet", [point(days[0], 0, 0)]);
    const model = buildStackedChart(days, [alpha, quiet, beta], "tokens");
    expect(model.all).toEqual([
      { name: "Alpha", color: seriesColor(0), total: 40 },
      { name: "Beta", color: seriesColor(1), total: 25 },
      { name: "Quiet", color: "", total: 0 },
    ]);
  });

  it("S-399: past eight series, the smallest fold into Other with their names", () => {
    const many = Array.from({ length: 10 }, (_, i) =>
      series(`s${i}`, `S${i}`, [point(days[0], (i + 1) * 10, 0)]),
    );
    const model = buildStackedChart(days, many, "tokens");
    expect(model.legend).toHaveLength(SERIES_SLOTS);
    // The seven largest (S3..S9) keep their own colour, in name order.
    expect(model.legend.slice(0, 7).map((l) => l.name)).toEqual(["S3", "S4", "S5", "S6", "S7", "S8", "S9"]);
    const other = model.legend[7];
    expect(other).toMatchObject({ name: "Other (3)", color: OTHER_COLOR, total: 60, members: ["S0", "S1", "S2"] });
    const otherSegment = model.columns[0].segments.at(-1);
    expect(otherSegment).toMatchObject({ name: "Other (3)", value: 60 });
    expect(otherSegment?.parts?.map((p) => p.name)).toEqual(["S0", "S1", "S2"]);
    expect(model.columns[0].total).toBe(550);
    // Folded series keep their own row in `all`, drawn in the Other grey.
    expect(model.all).toHaveLength(10);
    expect(model.all.find((e) => e.name === "S0")).toMatchObject({ color: OTHER_COLOR, total: 10 });
  });

  it("handles empty inputs", () => {
    const model = buildStackedChart([], [], "tokens");
    expect(model.columns).toEqual([]);
    expect(model.maxTotal).toBe(0);
    expect(model.hasData).toBe(false);
  });

  it("indexes by day string, not array position", () => {
    // Deliberately misaligned points: Beta's points array is ordered
    // [day2, day1]; day-keyed lookup must still place values correctly.
    const betaShuffled = series("b", "Beta", [point(days[2], 5, 0.05), point(days[1], 20, 0.2)]);
    const model = buildStackedChart(days, [alpha, betaShuffled], "tokens");
    expect(model.columns[1].total).toBe(50);
    expect(model.columns[2].segments[0]).toMatchObject({ name: "Beta", value: 5 });
  });

  it("falls back to series id when name is empty", () => {
    const nameless = series("zz", "", [point(days[0], 1, 0.01)]);
    const model = buildStackedChart(days, [nameless], "tokens");
    expect(model.legend[0].name).toBe("zz");
    expect(model.columns[0].segments[0].name).toBe("zz");
  });
});

describe("providerUsageMap", () => {
  it("indexes by provider id and tolerates undefined", () => {
    const map = providerUsageMap([
      { provider_id: "p1", provider_name: "One", tokens: 10, cost: 0.1, models: [] },
    ]);
    expect(map.get("p1")?.provider_name).toBe("One");
    expect(map.get("missing")).toBeUndefined();
    expect(providerUsageMap(undefined).size).toBe(0);
  });
});

// S-201: x-axis day labels render as DD-MMM (e.g. 01-Oct).
describe("formatDayLabel", () => {
  it("formats ISO days as DD-MMM", () => {
    expect(formatDayLabel("2026-10-01")).toBe("01-Oct");
    expect(formatDayLabel("2026-01-09")).toBe("09-Jan");
    expect(formatDayLabel("2026-12-31")).toBe("31-Dec");
    expect(formatDayLabel("2026-09-30")).toBe("30-Sep");
  });

  it("falls back to the raw string for unparseable input", () => {
    expect(formatDayLabel("not-a-date")).toBe("not-a-date");
    expect(formatDayLabel("2026-13-01")).toBe("2026-13-01");
    expect(formatDayLabel("")).toBe("");
  });

  it("tolerates null/undefined day (defensive ?? path)", () => {
    expect(formatDayLabel(null as unknown as string)).toBe(null);
    expect(formatDayLabel(undefined as unknown as string)).toBe(undefined);
  });
});

describe("defensive fallbacks", () => {
  it("pointValue coalesces missing cost/tokens to zero", () => {
    const noTokens = { day: "d", input_tokens: 0, output_tokens: 0, cost: 5 } as unknown as UsagePoint;
    const noCost = { day: "d", input_tokens: 0, output_tokens: 0, tokens: 7 } as unknown as UsagePoint;
    expect(pointValue(noTokens, "tokens")).toBe(0);
    expect(pointValue(noCost, "cost")).toBe(0);
  });

  it("buildStackedChart tolerates series without a points array", () => {
    const model = buildStackedChart(["2026-10-01"], [{ id: "s1", name: "S1" } as unknown as UsageSeries], "tokens");
    expect(model.columns[0].total).toBe(0);
    expect(model.hasData).toBe(false);
  });

  it("sumSeriesCost handles undefined series and missing points", () => {
    expect(sumSeriesCost(undefined)).toBe(0);
    expect(sumSeriesCost({ id: "s", name: "s" } as unknown as UsageSeries)).toBe(0);
    expect(sumSeriesCost(series("s", "s", [point("d1", 10, 1.5), point("d2", 20, 2.5)]))).toBeCloseTo(4);
  });
});
