// S-416: the three cards on the Cost tab (Costs board).
import { describe, expect, it } from "vitest";
import {
  costCards,
  costGroupNoun,
  isWholeMonth,
  projectedMonthCost,
  rangeDaysSoFar,
  type CostCardsInput,
  type CostSummaryPayload,
} from "./costs";
import { formatCostRangeShort } from "./dashboard";
import { formatMoneyCents } from "./format";

const today = new Date("2026-12-13T12:00:00Z");
const money = (n: number) => formatMoneyCents(n, "USD");
const december = { from: "2026-12-01", to: "2026-12-31" };

function summary(over: Partial<CostSummaryPayload> = {}): CostSummaryPayload {
  return {
    scope: "all",
    currency: "USD",
    days: [],
    mtd_start: "2026-12-01",
    total_cost: 900,
    mtd_cost: 412.8,
    running_cost: 412.8,
    by_squad: [],
    by_agent: [],
    by_model: [],
    by_provider: [],
    range: { ...december, cost: 412.8 },
    last7_cost: 210,
    ...over,
  };
}

function input(over: Partial<CostCardsInput> = {}): CostCardsInput {
  return {
    summary: summary(),
    range: december,
    today,
    isAdmin: true,
    platform: { default_monthly_usd: null, max_usd: null, platform_monthly_limit_usd: 1000, platform_mtd_cost: 412.8 },
    money,
    shortRange: formatCostRangeShort,
    ...over,
  };
}

describe("cost card helpers", () => {
  it("knows the current month and counts days so far", () => {
    expect(isWholeMonth("2026-12-01", "2026-12-31", today)).toBe(true);
    expect(isWholeMonth("2026-11-01", "2026-11-30", today)).toBe(false);
    expect(rangeDaysSoFar("2026-12-01", "2026-12-31", today)).toBe(13);
    expect(rangeDaysSoFar("2026-11-01", "2026-11-30", today)).toBe(30);
    expect(rangeDaysSoFar("2026-12-20", "2026-12-31", today)).toBe(0);
  });

  it("projects the month at the last 7 days' rate, or this month's", () => {
    // $412.80 + $30 a day for the 18 days left.
    expect(projectedMonthCost(412.8, 210, today)).toBeCloseTo(952.8);
    // Without last7: $412.80 / 13 a day.
    expect(projectedMonthCost(412.8, undefined, today)).toBeCloseTo(412.8 + (412.8 / 13) * 18);
  });

  it("names the legend's group", () => {
    expect(costGroupNoun("models", 7)).toBe("models");
    expect(costGroupNoun("squads", 1)).toBe("squad");
  });
});

describe("costCards", () => {
  it("matches the board for this month", () => {
    const [span, projection, limit] = costCards(input());
    expect(span).toEqual({ label: "December to date", value: "$412.80", sub: "13 of 31 days · whole platform" });
    expect(projection).toEqual({ label: "Projected for December", value: "$953", sub: "at the last 7 days' rate" });
    expect(limit).toEqual({
      label: "Platform limit",
      value: "$1,000",
      sub: "$587.20 left · projection is close to the limit",
      meter: { pct: 41.28, over: false },
    });
  });

  it("labels another range with its dates", () => {
    const [span] = costCards(
      input({ range: { from: "2026-11-01", to: "2026-11-30" }, summary: summary({ range: { from: "2026-11-01", to: "2026-11-30", cost: 650 } }) }),
    );
    expect(span).toEqual({ label: "Cost", value: "$650.00", sub: "30 days · whole platform", aside: "1 – 30 Nov" });
  });

  it("falls back to month to date on a control plane without range or last7", () => {
    const [span, projection] = costCards(input({ summary: summary({ range: undefined, last7_cost: undefined }) }));
    expect(span.value).toBe("$412.80");
    expect(projection.sub).toBe("at this month's daily rate");
    const [other] = costCards(input({ range: { from: "2026-11-01", to: "2026-11-30" }, summary: summary({ range: undefined }) }));
    expect(other.value).toBe("—");
  });

  it("flags a limit that is already passed, or a projection past it", () => {
    const over = costCards(input({ platform: { default_monthly_usd: null, max_usd: null, platform_monthly_limit_usd: 400, platform_mtd_cost: 412.8 } }))[2];
    expect(over).toMatchObject({ sub: "$12.80 over this month", meter: { pct: 100, over: true }, attention: true });
    const heading = costCards(input({ platform: { default_monthly_usd: null, max_usd: null, platform_monthly_limit_usd: 900, platform_mtd_cost: 412.8 } }))[2];
    expect(heading.sub).toBe("$487.20 left · projection is over the limit");
    const calm = costCards(input({ summary: summary({ last7_cost: 7 }) }))[2];
    expect(calm.sub).toBe("$587.20 left · projection is within the limit");
  });

  it("shows the caller's own budget to non-admins", () => {
    const none = costCards(input({ isAdmin: false, platform: null, summary: summary({ scope: "personal" }) }));
    expect(none[0].sub).toBe("13 of 31 days · your squads");
    expect(none[2]).toEqual({ label: "My monthly budget", value: "No limit", sub: "ask a platform admin to set one" });
    const budget = costCards(
      input({
        isAdmin: false,
        platform: null,
        summary: summary({
          mtd_cost: 20,
          last7_cost: 7,
          budget: { user_id: "u1", monthly_budget_usd: 50, mtd_cost: 20, remaining_usd: 30, over_budget: false },
        }),
      }),
    )[2];
    expect(budget).toMatchObject({ label: "My monthly budget", value: "$50", sub: "$30.00 left · projection is within the limit" });
  });

  it("asks an admin without a platform limit to set one", () => {
    const limit = costCards(input({ platform: { default_monthly_usd: null, max_usd: null, platform_monthly_limit_usd: null, platform_mtd_cost: 0 } }))[2];
    expect(limit).toEqual({ label: "Platform limit", value: "No limit", sub: "set one on the Budget tab" });
  });
});
