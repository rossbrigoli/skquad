// S-461: memory tidy-up client helpers.
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("./api", () => ({ apiPost: vi.fn() }));

import { apiPost } from "./api";
import {
  appliedNote,
  applyTidyUp,
  discardTidyUp,
  failureText,
  opIsStale,
  planHeadline,
  startTidyUp,
  TIDY_UP_FAILURE_SHOWN_MS,
  tidyUpCard,
  tidyUpCounts,
  tidyUpListPath,
  tidyUpPlanPath,
  tokenSaving,
  type TidyUpOp,
  type TidyUpPlan,
} from "./memoryTidyUp";

const mockedPost = vi.mocked(apiPost);

const NOW = Date.parse("2026-12-15T12:00:00Z");

function plan(overrides: Partial<TidyUpPlan> = {}): TidyUpPlan {
  return {
    id: "p-1",
    agent_id: "ag-1",
    status: "planning",
    ops: [],
    tokens_before: 0,
    tokens_after: 0,
    created_at: "2026-12-15T11:00:00Z",
    updated_at: "2026-12-15T11:30:00Z",
    expires_at: "2026-12-22T11:00:00Z",
    ...overrides,
  };
}

const drop = (id: string, mem: string): TidyUpOp => ({ id, kind: "drop", ids: [mem], reason: "noise" });
const merge = (id: string, mems: string[]): TidyUpOp => ({ id, kind: "merge", ids: mems, content: "merged", reason: "same" });

beforeEach(() => mockedPost.mockReset());

describe("paths and calls", () => {
  it("builds the plan paths", () => {
    expect(tidyUpListPath("ag-1")).toBe("/agents/ag-1/memory/compactions");
    expect(tidyUpPlanPath("ag-1", "p/1")).toBe("/agents/ag-1/memory/compactions/p%2F1");
  });

  it("starts, applies and discards", async () => {
    mockedPost.mockResolvedValue(plan());
    await startTidyUp("ag-1", "tok");
    await applyTidyUp("ag-1", "p-1", ["s0-1"], "tok");
    await discardTidyUp("ag-1", "p-1", "tok");
    expect(mockedPost.mock.calls).toEqual([
      ["/agents/ag-1/memory/compactions", "tok", {}],
      ["/agents/ag-1/memory/compactions/p-1/apply", "tok", { skip: ["s0-1"] }],
      ["/agents/ag-1/memory/compactions/p-1/discard", "tok", {}],
    ]);
  });
});

describe("tidyUpCard", () => {
  it("is idle with no plans or a closed newest plan", () => {
    expect(tidyUpCard([], NOW, "")).toEqual({ kind: "idle" });
    expect(tidyUpCard([plan({ status: "applied" })], NOW, "")).toEqual({ kind: "idle" });
    expect(tidyUpCard([plan({ status: "discarded" })], NOW, "")).toEqual({ kind: "idle" });
  });

  it("shows an open plan", () => {
    const p = plan({ status: "ready" });
    expect(tidyUpCard([p, plan({ id: "old", status: "failed" })], NOW, "")).toEqual({ kind: "ready", plan: p });
    const q = plan();
    expect(tidyUpCard([q], NOW, "p-1")).toEqual({ kind: "planning", plan: q });
  });

  it("shows a recent failure until it is dismissed or a day old", () => {
    const failed = plan({ status: "failed" });
    expect(tidyUpCard([failed], NOW, "")).toEqual({ kind: "failed", plan: failed });
    const expired = plan({ status: "expired" });
    expect(tidyUpCard([expired], NOW, "")).toEqual({ kind: "failed", plan: expired });
    expect(tidyUpCard([failed], NOW, "p-1")).toEqual({ kind: "idle" });
    const old = plan({ status: "failed", updated_at: new Date(NOW - TIDY_UP_FAILURE_SHOWN_MS - 1).toISOString() });
    expect(tidyUpCard([old], NOW, "")).toEqual({ kind: "idle" });
    expect(tidyUpCard([plan({ status: "failed", updated_at: "not a date" })], NOW, "")).toEqual({ kind: "idle" });
  });
});

describe("counts and wording", () => {
  const ops = [drop("a", "m1"), drop("b", "m2"), merge("c", ["m3", "m4", "m5"])];

  it("counts changes and memories", () => {
    expect(tidyUpCounts(ops)).toEqual({ removals: 2, merges: 1, removed: 5, added: 1 });
  });

  it("describes the plan", () => {
    expect(planHeadline([])).toBe("The agent found nothing worth changing.");
    expect(planHeadline([drop("a", "m1")])).toBe("The agent proposes to remove 1 memory.");
    expect(planHeadline([merge("c", ["m3", "m4"])])).toBe("The agent proposes to merge 2 into 1.");
    expect(planHeadline(ops)).toBe("The agent proposes to remove 2 memories and merge 3 into 1.");
  });

  it("describes the size saving only when there is one", () => {
    expect(tokenSaving(0, 0)).toBe("");
    expect(tokenSaving(100, 100)).toBe("");
    expect(tokenSaving(100, 120)).toBe("");
    expect(tokenSaving(1000, 400)).toBe(`About ${(1000).toLocaleString()} → 400 tokens (60% smaller)`);
  });

  it("spots ops whose memories are gone", () => {
    const sources = { m1: { content: "x", provenance: "task_completion", created_at: "" } };
    expect(opIsStale(drop("a", "m1"), sources)).toBe(false);
    expect(opIsStale(merge("c", ["m1", "m2"]), sources)).toBe(true);
    expect(opIsStale(drop("a", "m1"), undefined)).toBe(true);
  });

  it("explains a failure", () => {
    expect(failureText(plan({ status: "expired" }))).toBe("The last tidy-up plan expired before it was applied.");
    expect(failureText(plan({ status: "failed", failure_reason: "the tidy-up task ended without a plan" }))).toBe(
      "The last tidy-up did not finish: the tidy-up task ended without a plan.",
    );
    expect(failureText(plan({ status: "failed", failure_reason: "  " }))).toBe("The last tidy-up did not finish.");
  });

  it("sums up an applied plan", () => {
    expect(appliedNote(plan({ status: "applied" }))).toBe("Memory tidied up.");
    const result = (r: Partial<NonNullable<TidyUpPlan["result"]>>) =>
      plan({ status: "applied", result: { applied_ops: 1, removed_entries: 1, created_entries: 0, ...r } });
    expect(appliedNote(result({}))).toBe("Memory tidied up: removed 1 memory.");
    expect(appliedNote(result({ removed_entries: 5, created_entries: 1 }))).toBe(
      "Memory tidied up: removed 5 memories and added 1 merged one.",
    );
    expect(
      appliedNote(result({ removed_entries: 6, created_entries: 2, skipped: [{ op_id: "x", reason: "changed" }] })),
    ).toBe("Memory tidied up: removed 6 memories and added 2 merged ones. 1 change was skipped because its memories changed.");
    expect(
      appliedNote(
        result({
          skipped: [
            { op_id: "x", reason: "changed" },
            { op_id: "y", reason: "gone" },
          ],
        }),
      ),
    ).toBe("Memory tidied up: removed 1 memory. 2 changes were skipped because their memories changed.");
  });
});
