// S-461: jsdom tests for the "Tidy up memory" card and its plan review.
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  byPath: {} as Record<string, { data?: unknown; error?: string }>,
  polls: [] as [string, number][],
  refresh: vi.fn(),
}));

vi.mock("../lib/useApi", () => ({
  useApi: (path: string, pollMs = 0) => {
    state.polls.push([path, pollMs]);
    const hit = state.byPath[path] ?? {};
    return { data: hit.data ?? null, loading: false, error: hit.error ?? "", refresh: state.refresh };
  },
}));

vi.mock("../lib/api", () => {
  class ApiError extends Error {
    status: number;
    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  }
  return { apiPost: vi.fn(), ApiError };
});

import { apiPost, ApiError } from "../lib/api";
import type { TidyUpPlan, TidyUpPlanView } from "../lib/memoryTidyUp";
import { MemoryTidyUp } from "./MemoryTidyUp";

const mockedPost = vi.mocked(apiPost);
const LIST = "/agents/ag-1/memory/compactions";
const PLAN = `${LIST}/p-1`;

function plan(overrides: Partial<TidyUpPlanView> = {}): TidyUpPlanView {
  return {
    id: "p-1",
    agent_id: "ag-1",
    squad_id: "sq-1",
    task_id: "t-1",
    status: "planning",
    ops: [],
    tokens_before: 0,
    tokens_after: 0,
    created_at: new Date().toISOString(),
    updated_at: new Date().toISOString(),
    expires_at: "2027-01-01T00:00:00Z",
    ...overrides,
  };
}

const source = (content: string) => ({ content, provenance: "task_completion", created_at: "2026-12-01T00:00:00Z" });

const readyPlan: TidyUpPlanView = plan({
  status: "ready",
  tokens_before: 1000,
  tokens_after: 600,
  ops: [
    { id: "s0-1", kind: "drop", ids: ["m1"], reason: "duplicate of m2" },
    { id: "s0-2", kind: "merge", ids: ["m2", "m3"], content: "Deploys run on Fridays via the pipeline.", reason: "same topic" },
    { id: "s0-3", kind: "drop", ids: ["m9"], reason: "out of date" },
  ],
  sources: { m1: source("Deploys on Fridays"), m2: source("Deploy day is Friday"), m3: source("Use the pipeline") },
});

const onApplied = vi.fn();

function show(plans: TidyUpPlan[], props: { supported?: boolean; memoryCount?: number } = {}) {
  state.byPath[LIST] = { data: { plans } };
  return render(
    <MemoryTidyUp
      agentId="ag-1"
      token="tok"
      supported={props.supported ?? true}
      memoryCount={props.memoryCount ?? 5}
      onApplied={onApplied}
    />,
  );
}

const card = () => screen.getByRole("region", { name: "Tidy up memory" });

beforeEach(() => {
  state.byPath = {};
  state.polls = [];
  state.refresh.mockReset();
  mockedPost.mockReset();
  onApplied.mockReset();
});

describe("when the card shows", () => {
  it("stays hidden without server support, fetching nothing", () => {
    show([], { supported: false });
    expect(screen.queryByRole("region", { name: "Tidy up memory" })).not.toBeInTheDocument();
    expect(state.polls.every(([path]) => path === "")).toBe(true);
  });

  it("stays hidden with fewer than two memories and nothing open", () => {
    show([], { memoryCount: 1 });
    expect(screen.queryByRole("region", { name: "Tidy up memory" })).not.toBeInTheDocument();
  });
});

describe("starting a tidy-up", () => {
  it("asks first, then starts and refreshes", async () => {
    show([]);
    expect(card()).toHaveTextContent("You review the plan before anything changes.");
    await userEvent.click(within(card()).getByRole("button", { name: "Tidy up" }));
    const dialog = screen.getByRole("dialog", { name: "Tidy up memory?" });
    expect(dialog).toHaveTextContent("uses the agent's model");
    mockedPost.mockResolvedValue(plan());
    await userEvent.click(within(dialog).getByRole("button", { name: "Start tidy-up" }));
    expect(mockedPost).toHaveBeenCalledWith(LIST, "tok", {});
    expect(state.refresh).toHaveBeenCalled();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("shows why a start failed, and Cancel closes", async () => {
    show([]);
    await userEvent.click(within(card()).getByRole("button", { name: "Tidy up" }));
    mockedPost.mockRejectedValueOnce(new ApiError(409, "a tidy-up is already open for this agent"));
    await userEvent.click(screen.getByRole("button", { name: "Start tidy-up" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Starting the tidy-up failed: a tidy-up is already open for this agent");
    mockedPost.mockRejectedValueOnce(new Error("network"));
    await userEvent.click(screen.getByRole("button", { name: "Start tidy-up" }));
    expect(screen.getByRole("alert")).toHaveTextContent(/^Starting the tidy-up failed\.$/);
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });
});

describe("while the agent plans", () => {
  it("polls, links the task, and can stop", async () => {
    show([plan()]);
    expect(card()).toHaveTextContent("Tidying up…");
    expect(within(card()).getByRole("link", { name: "Open the task" })).toHaveAttribute("href", "/squads/sq-1/tasks/t-1");
    expect(state.polls.at(-1)).toEqual([LIST, 5000]);
    mockedPost.mockResolvedValue(plan({ status: "discarded" }));
    await userEvent.click(within(card()).getByRole("button", { name: "Stop" }));
    expect(mockedPost).toHaveBeenCalledWith(`${PLAN}/discard`, "tok", {});
    expect(state.refresh).toHaveBeenCalled();
  });

  it("reports a failed stop and leaves out the link without a task", async () => {
    show([plan({ task_id: "" })]);
    expect(within(card()).queryByRole("link")).not.toBeInTheDocument();
    mockedPost.mockRejectedValue(new ApiError(409, "this tidy-up is already closed"));
    await userEvent.click(within(card()).getByRole("button", { name: "Stop" }));
    expect(within(card()).getByRole("alert")).toHaveTextContent("Stopping the tidy-up failed: this tidy-up is already closed");
  });
});

describe("a ready plan", () => {
  it("sums it up on the card and can be discarded there", async () => {
    show([readyPlan]);
    expect(card()).toHaveTextContent(
      "The plan is ready. The agent proposes to remove 2 memories and merge 2 into 1. About 1,000 → 600 tokens (40% smaller). Review it to choose what to apply.",
    );
    expect(state.polls.at(-1)).toEqual([LIST, 0]);
    mockedPost.mockResolvedValue(plan({ status: "discarded" }));
    await userEvent.click(within(card()).getByRole("button", { name: "Discard" }));
    expect(mockedPost).toHaveBeenCalledWith(`${PLAN}/discard`, "tok", {});
  });

  it("an empty plan has nothing to review", () => {
    show([plan({ status: "ready", ops: null })]);
    expect(card()).toHaveTextContent("The plan is ready. The agent found nothing worth changing.");
    expect(card()).not.toHaveTextContent("Review it");
  });

  it("reviews each change and applies only the ticked ones", async () => {
    state.byPath[PLAN] = { data: readyPlan };
    show([readyPlan]);
    await userEvent.click(within(card()).getByRole("button", { name: "Review" }));
    const dialog = screen.getByRole("dialog", { name: "Review the tidy-up" });
    expect(dialog).toHaveTextContent("Why: duplicate of m2");
    expect(dialog).toHaveTextContent("Deploys run on Fridays via the pipeline.");
    expect(dialog).toHaveTextContent("Replaces 2 memories");
    // m9 is gone: that change is shown but cannot be applied.
    const stale = within(dialog).getByRole("checkbox", { name: "Apply: remove: a memory that is no longer there" });
    expect(stale).toBeDisabled();
    expect(stale).not.toBeChecked();
    expect(dialog).toHaveTextContent("No longer in memory.");
    expect(dialog).toHaveTextContent("it will be skipped");

    const remove = within(dialog).getByRole("checkbox", { name: "Apply: remove: Deploys on Fridays" });
    const join = within(dialog).getByRole("checkbox", { name: "Apply: merge 2 memories: Deploys run on Fridays via the pipeline." });
    expect(within(dialog).getByRole("button", { name: "Apply 2 changes" })).toBeEnabled();
    await userEvent.click(within(dialog).getByRole("button", { name: "Untick all" }));
    expect(within(dialog).getByRole("button", { name: "Apply 0 changes" })).toBeDisabled();
    await userEvent.click(within(dialog).getByRole("button", { name: "Tick all" }));
    await userEvent.click(remove);
    expect(remove).not.toBeChecked();
    await userEvent.click(remove);
    await userEvent.click(remove);
    expect(join).toBeChecked();

    mockedPost.mockResolvedValue(
      plan({ status: "applied", result: { applied_ops: 1, removed_entries: 2, created_entries: 1 } }),
    );
    await userEvent.click(within(dialog).getByRole("button", { name: "Apply 1 change" }));
    expect(mockedPost).toHaveBeenCalledWith(`${PLAN}/apply`, "tok", { skip: ["s0-1"] });
    expect(onApplied).toHaveBeenCalledWith("Memory tidied up: removed 2 memories and added 1 merged one.");
    expect(state.refresh).toHaveBeenCalled();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("shows a failed apply and can discard from the review", async () => {
    state.byPath[PLAN] = { data: readyPlan };
    show([readyPlan]);
    await userEvent.click(within(card()).getByRole("button", { name: "Review" }));
    const dialog = screen.getByRole("dialog", { name: "Review the tidy-up" });
    mockedPost.mockRejectedValueOnce(new ApiError(409, "this tidy-up is no longer waiting to be applied"));
    await userEvent.click(within(dialog).getByRole("button", { name: "Apply 2 changes" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent(
      "Apply failed: this tidy-up is no longer waiting to be applied",
    );
    mockedPost.mockRejectedValueOnce(new Error("offline"));
    await userEvent.click(within(dialog).getByRole("button", { name: "Discard plan" }));
    expect(within(dialog).getByRole("alert")).toHaveTextContent(/^Discard failed\.$/);
    mockedPost.mockResolvedValueOnce(plan({ status: "discarded" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Discard plan" }));
    expect(mockedPost).toHaveBeenLastCalledWith(`${PLAN}/discard`, "tok", {});
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(onApplied).not.toHaveBeenCalled();
  });

  it("shows the plan's loading and error states, and Cancel closes", async () => {
    show([readyPlan]);
    await userEvent.click(within(card()).getByRole("button", { name: "Review" }));
    expect(screen.getByRole("dialog")).toHaveTextContent("Loading the plan…");
    expect(screen.getByRole("button", { name: "Discard plan" })).toBeDisabled();
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    state.byPath[PLAN] = { error: "404 not found" };
    await userEvent.click(within(card()).getByRole("button", { name: "Review" }));
    expect(screen.getByRole("dialog")).toHaveTextContent("Plan unavailable: 404 not found");
  });

  it("a single change has no bulk buttons and no saving line", async () => {
    const single = plan({ status: "ready", ops: [{ id: "s0-1", kind: "drop", ids: ["m1"] }], sources: { m1: source("x") } });
    state.byPath[PLAN] = { data: single };
    show([single]);
    expect(card()).not.toHaveTextContent("tokens");
    await userEvent.click(within(card()).getByRole("button", { name: "Review" }));
    const dialog = screen.getByRole("dialog");
    expect(within(dialog).queryByRole("button", { name: "Tick all" })).not.toBeInTheDocument();
    expect(dialog).not.toHaveTextContent("Why:");
    expect(within(dialog).getByRole("button", { name: "Apply 1 change" })).toBeEnabled();
  });
});

describe("a tidy-up that did not finish", () => {
  it("says why, can be dismissed, and can be tried again", async () => {
    show([plan({ status: "failed", failure_reason: "the tidy-up task ended without a plan" })]);
    expect(card()).toHaveTextContent("The last tidy-up did not finish: the tidy-up task ended without a plan.");
    await userEvent.click(within(card()).getByRole("button", { name: "Try again" }));
    expect(screen.getByRole("dialog", { name: "Tidy up memory?" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await userEvent.click(within(card()).getByRole("button", { name: "Dismiss" }));
    expect(card()).toHaveTextContent("Tidy up memory.");
  });

  it("a dismissed failure with one memory hides the card", async () => {
    show([plan({ status: "expired" })], { memoryCount: 1 });
    expect(card()).toHaveTextContent("expired before it was applied");
    await userEvent.click(within(card()).getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByRole("region", { name: "Tidy up memory" })).not.toBeInTheDocument();
  });
});
