// S-348: jsdom behaviour tests for AgentScheduledJobsPanel. Covers:
// error/empty states, row rendering (active/paused/auto-disabled,
// schedule labels, next/last fire), pause/resume round-trips with note
// + refresh, ApiError failure note, and the delete confirm flow.
// S-442: routine cards, and creating and editing routines in the dialog
// (schedule kinds, validation, error codes, only changed fields sent).
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  payload: null as unknown,
  loading: false,
  error: "",
  refresh: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token" }),
}));

vi.mock("../lib/useApi", () => ({
  useApi: () => ({
    data: state.payload,
    loading: state.loading,
    error: state.error,
    refresh: state.refresh,
  }),
}));

vi.mock("../lib/api", () => {
  class ApiError extends Error {
    status: number;
    body: unknown;
    constructor(status: number, message: string, body?: unknown) {
      super(message);
      this.name = "ApiError";
      this.status = status;
      this.body = body;
    }
  }
  return { ApiError };
});

vi.mock("../lib/scheduledJobs", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../lib/scheduledJobs")>();
  return {
    ...actual,
    pauseScheduledJob: vi.fn(),
    resumeScheduledJob: vi.fn(),
    deleteScheduledJob: vi.fn(),
    createScheduledJob: vi.fn(),
    updateScheduledJob: vi.fn(),
  };
});

import {
  browserTimezone,
  createScheduledJob,
  updateScheduledJob,
  deleteScheduledJob,
  pauseScheduledJob,
  resumeScheduledJob,
  type ScheduledJob,
} from "../lib/scheduledJobs";
import { AgentScheduledJobsPanel } from "./AgentScheduledJobsPanel";

const mockedPause = vi.mocked(pauseScheduledJob);
const mockedResume = vi.mocked(resumeScheduledJob);
const mockedDelete = vi.mocked(deleteScheduledJob);
const mockedCreate = vi.mocked(createScheduledJob);
const mockedUpdate = vi.mocked(updateScheduledJob);

function job(overrides: Partial<ScheduledJob> = {}): ScheduledJob {
  const base: ScheduledJob = {
    id: "job-00000001",
    agent_id: "ag-1",
    squad_id: "sq-1",
    title: "nightly report",
    message: "run the nightly report",
    schedule_kind: "every",
    schedule_spec: { interval_seconds: 3600 },
    enabled: true,
    next_run_at: "2026-12-11T03:00:00Z",
    fail_count: 0,
    created_by_type: "agent",
    created_by_id: "ag-1",
    created_at: "2026-12-10T01:00:00Z",
  };
  return Object.assign(base, overrides);
}

beforeEach(() => {
  state.payload = null;
  state.loading = false;
  state.error = "";
  state.refresh.mockReset();
  mockedPause.mockReset();
  mockedResume.mockReset();
  mockedDelete.mockReset();
  mockedCreate.mockReset();
  mockedUpdate.mockReset();
});

describe("AgentScheduledJobsPanel", () => {
  it("shows progress until the first load, then offers to create a routine", () => {
    state.loading = true;
    const { rerender } = render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByRole("status")).toHaveTextContent("Loading routines…");
    expect(screen.queryByRole("button", { name: /New routine/ })).not.toBeInTheDocument();
    state.loading = false;
    state.payload = { jobs: [] };
    rerender(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.queryByText("Loading routines…")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: /New routine/ })).toBeEnabled();
  });

  it("shows the unavailable note on error", () => {
    state.error = "403 forbidden";
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByText(/Routines unavailable: 403 forbidden/)).toBeInTheDocument();
  });

  it("shows the empty state with a way to create the first routine", async () => {
    state.payload = { jobs: [] };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByText(/No routines yet/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /New routine/ }));
    expect(screen.getByRole("heading", { name: "New routine" })).toBeInTheDocument();
  });

  it("renders active, paused and stopped routines as cards with their controls", () => {
    state.payload = {
      jobs: [
        job(),
        job({ id: "job-paused0", title: "weekly tidy", enabled: false }),
        job({
          id: "job-auto000",
          title: "broken thing",
          enabled: false,
          fail_count: 5,
          disabled_reason: "auto-disabled after 5 consecutive failures: boom",
        }),
      ],
    };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getAllByTestId("routine")).toHaveLength(3);
    expect(screen.getByRole("heading", { name: "nightly report" })).toBeInTheDocument();
    expect(screen.getAllByText("Every hour")).toHaveLength(3);
    expect(screen.getByText("Active")).toBeInTheDocument();
    expect(screen.getByText("Paused")).toBeInTheDocument();
    expect(screen.getByText("Stopped")).toBeInTheDocument();
    expect(screen.getByText(/1 active/)).toBeInTheDocument();
    expect(screen.getByRole("switch", { name: "Enabled: nightly report" })).toHaveAttribute("aria-checked", "true");
    expect(screen.getByRole("switch", { name: "Enabled: weekly tidy" })).toHaveAttribute("aria-checked", "false");
    expect(screen.getByRole("switch", { name: "Enabled: broken thing" })).toHaveAttribute("aria-checked", "false");
    expect(screen.getByText(/Stopped after 5 failed runs\. Last error: boom\./)).toBeInTheDocument();
    expect(screen.queryByText(/auto-disabled after/)).not.toBeInTheDocument();
    expect(screen.getAllByText("Not yet")).toHaveLength(3);
    expect(screen.getAllByText("The agent")).toHaveLength(3);
    expect(screen.getAllByRole("button", { name: /^Edit / })).toHaveLength(3);
  });

  it("names an untitled routine by its first line and says a person set it up", () => {
    state.payload = {
      jobs: [
        job({
          title: "",
          message: "Check the queue\nthen report",
          created_by_type: "user",
          schedule_kind: "cron",
          schedule_spec: { expression: "0 9 * * 1-5", timezone: "Australia/Adelaide" },
        }),
      ],
    };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByRole("heading", { name: "Check the queue" })).toBeInTheDocument();
    expect(screen.getByText("then report")).toBeInTheDocument();
    expect(screen.queryAllByText(/Check the queue/)).toHaveLength(1);
    expect(screen.getByText("Weekdays at 09:00")).toBeInTheDocument();
    expect(screen.getByText("0 9 * * 1-5 · Australia/Adelaide")).toBeInTheDocument();
    expect(screen.getByText("A person")).toBeInTheDocument();
  });

  it("words last runs, long text and a stopped routine's single failure", () => {
    const longLine = "L".repeat(100);
    state.payload = {
      jobs: [
        job({ id: "j-zero", title: "zero time", last_run_at: "0001-01-01T00:00:00Z" }),
        job({ id: "j-fail", title: "failing", last_run_at: "2026-12-11T02:00:00Z", last_run_status: "failed" }),
        job({ id: "j-run", title: "starting", last_run_at: "2026-12-11T02:00:00Z", last_run_status: "running" }),
        job({ id: "j-ok", title: "fine", last_run_at: "2026-12-11T02:00:00Z", last_run_status: "fired", message: "M".repeat(300) }),
        job({ id: "j-long", title: "", message: longLine }),
        job({ id: "j-empty", title: "", message: "   " }),
        job({ id: "j-one", title: "one failure", enabled: false, fail_count: 1, disabled_reason: "board unavailable" }),
        job({ id: "j-bad", title: "bad time", last_run_at: "garbage" }),
      ],
    };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getAllByText("Not yet")).toHaveLength(5);
    expect(screen.getByText(/· failed$/)).toBeInTheDocument();
    expect(screen.getByText(/· starting$/)).toBeInTheDocument();
    expect(screen.getByText(`${"M".repeat(240)}…`)).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: `${"L".repeat(80)}…` })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Untitled routine" })).toBeInTheDocument();
    expect(screen.getByText(/Stopped after 1 failed run\. Last error: board unavailable\./)).toBeInTheDocument();
  });

  it("shows the empty state when the response has no list", () => {
    state.payload = {};
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByText(/No routines yet/)).toBeInTheDocument();
  });

  it("notes a resume that failed without an API error", async () => {
    state.payload = { jobs: [job({ enabled: false })] };
    mockedResume.mockRejectedValue(new Error("network"));
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("switch", { name: "Enabled: nightly report" }));
    await waitFor(() => expect(screen.getByText("Resume failed.")).toBeInTheDocument());
  });

  it("pauses a job and refreshes", async () => {
    state.payload = { jobs: [job()] };
    mockedPause.mockResolvedValue(job({ enabled: false }));
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("switch", { name: "Enabled: nightly report" }));
    await waitFor(() => expect(mockedPause).toHaveBeenCalledWith("tok", "ag-1", "job-00000001"));
    await waitFor(() => expect(screen.getByText(/Paused nightly report/)).toBeInTheDocument());
    expect(state.refresh).toHaveBeenCalled();
  });

  it("resumes a paused job", async () => {
    state.payload = { jobs: [job({ enabled: false })] };
    mockedResume.mockResolvedValue(job());
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("switch", { name: "Enabled: nightly report" }));
    await waitFor(() => expect(mockedResume).toHaveBeenCalledWith("tok", "ag-1", "job-00000001"));
    await waitFor(() => expect(screen.getByText(/Resumed nightly report/)).toBeInTheDocument());
  });

  it("surfaces a failed pause with the API error message", async () => {
    const { ApiError } = await import("../lib/api");
    state.payload = { jobs: [job()] };
    mockedPause.mockRejectedValue(new ApiError(500, "database unavailable"));
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("switch", { name: "Enabled: nightly report" }));
    await waitFor(() => expect(screen.getByText(/Pause failed: database unavailable/)).toBeInTheDocument());
  });

  it("explains a resume refused because routines are switched off", async () => {
    const { ApiError } = await import("../lib/api");
    state.payload = { jobs: [job({ enabled: false })] };
    mockedResume.mockRejectedValue(
      new ApiError(403, "the cron built-in tool is disabled by platform policy", { error: { code: "cron_disabled" } }),
    );
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("switch", { name: "Enabled: nightly report" }));
    await waitFor(() => expect(screen.getByText(/Resume failed. Routines are switched off/)).toBeInTheDocument());
  });

  it("S-460: while scheduling is off, says so, holds active routines and locks switching on", async () => {
    state.payload = {
      scheduling_enabled: false,
      jobs: [job(), job({ id: "job-paused0", title: "weekly tidy", enabled: false })],
    };
    mockedPause.mockResolvedValue(job({ enabled: false }));
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByRole("status")).toHaveTextContent(/Scheduling is turned off for the whole platform/);
    expect(screen.getByText("On hold")).toBeInTheDocument();
    expect(screen.queryByText("Active")).not.toBeInTheDocument();
    expect(screen.getByText("When scheduling is back on")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /New routine/ })).toBeDisabled();

    const paused = screen.getByRole("switch", { name: "Enabled: weekly tidy" });
    expect(paused).toHaveAttribute("aria-disabled", "true");
    await userEvent.click(paused);
    expect(mockedResume).not.toHaveBeenCalled();

    // Pausing still works while scheduling is off.
    await userEvent.click(screen.getByRole("switch", { name: "Enabled: nightly report" }));
    await waitFor(() => expect(mockedPause).toHaveBeenCalledWith("tok", "ag-1", "job-00000001"));
  });

  it("S-460: the empty state cannot create while scheduling is off", () => {
    state.payload = { jobs: [], scheduling_enabled: false };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByRole("button", { name: /New routine/ })).toBeDisabled();
  });

  it("S-460: a one-off that ran is Done and one that was missed says why, with no switch", () => {
    state.payload = {
      jobs: [
        job({ id: "job-done000", title: "done once", enabled: false, schedule_kind: "at", schedule_spec: { at: "2020-01-01T00:00:00Z" }, disabled_reason: "one-shot job completed" }),
        job({ id: "job-miss000", title: "missed once", enabled: false, schedule_kind: "at", schedule_spec: { at: "2020-01-01T00:00:00Z" }, disabled_reason: "missed while scheduling was off" }),
      ],
    };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByText("Done")).toBeInTheDocument();
    expect(screen.getByText("Missed")).toBeInTheDocument();
    expect(screen.getByText(/Its time passed while scheduling was off, so it did not run/)).toBeInTheDocument();
    expect(screen.queryByText(/Stopped after/)).not.toBeInTheDocument();
    expect(screen.queryByRole("switch")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Edit missed once" })).toBeInTheDocument();
  });

  it("deletes only after confirmation", async () => {
    state.payload = { jobs: [job()] };
    mockedDelete.mockResolvedValue(undefined);
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("button", { name: "Delete nightly report" }));
    expect(screen.getByText("Delete routine")).toBeInTheDocument();
    expect(mockedDelete).not.toHaveBeenCalled();
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(mockedDelete).toHaveBeenCalledWith("tok", "ag-1", "job-00000001"));
    await waitFor(() => expect(screen.getByText(/Deleted nightly report/)).toBeInTheDocument());
  });

  it("cancels the delete without calling the API", async () => {
    state.payload = { jobs: [job()] };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("button", { name: "Delete nightly report" }));
    await userEvent.click(screen.getByRole("button", { name: /cancel/i }));
    expect(mockedDelete).not.toHaveBeenCalled();
  });

  describe("creating a routine", () => {
    it("creates a repeating routine with the default daily schedule", async () => {
      state.payload = { jobs: [job()] };
      mockedCreate.mockResolvedValue(job({ id: "job-new", title: "Morning summary" }));
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: /New routine/ }));
      await userEvent.type(screen.getByLabelText("Name"), "Morning summary");
      await userEvent.type(screen.getByLabelText("Instructions"), "Summarise yesterday.");
      expect(screen.getByText("Runs: Every day")).toBeInTheDocument();
      await userEvent.click(screen.getByRole("button", { name: "Create routine" }));
      await waitFor(() =>
        expect(mockedCreate).toHaveBeenCalledWith("tok", "ag-1", {
          title: "Morning summary",
          message: "Summarise yesterday.",
          schedule: { kind: "every", interval_seconds: 86400 },
        }),
      );
      await waitFor(() => expect(screen.getByText("Created Morning summary.")).toBeInTheDocument());
      expect(screen.queryByRole("heading", { name: "New routine" })).not.toBeInTheDocument();
      expect(state.refresh).toHaveBeenCalled();
    });

    it("refuses to create a routine without instructions", async () => {
      state.payload = { jobs: [] };
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: /New routine/ }));
      await userEvent.click(screen.getByRole("button", { name: "Create routine" }));
      expect(screen.getByText("Tell the agent what to do.")).toBeInTheDocument();
      expect(mockedCreate).not.toHaveBeenCalled();
    });

    it("builds a cron schedule from a preset in the browser's time zone", async () => {
      state.payload = { jobs: [] };
      mockedCreate.mockResolvedValue(job());
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: /New routine/ }));
      await userEvent.type(screen.getByLabelText("Instructions"), "Weekly check");
      await userEvent.click(screen.getByRole("button", { name: "On a schedule" }));
      await userEvent.click(screen.getByRole("button", { name: "Mondays 09:00" }));
      expect(screen.getByText(`Runs: Every Monday at 09:00 (${browserTimezone()})`)).toBeInTheDocument();
      await userEvent.click(screen.getByRole("button", { name: "Create routine" }));
      await waitFor(() =>
        expect(mockedCreate).toHaveBeenCalledWith("tok", "ag-1", {
          message: "Weekly check",
          schedule: { kind: "cron", expression: "0 9 * * 1", timezone: browserTimezone() },
        }),
      );
    });

    it("flags a cron expression without five fields", async () => {
      state.payload = { jobs: [] };
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: /New routine/ }));
      await userEvent.type(screen.getByLabelText("Instructions"), "x");
      await userEvent.click(screen.getByRole("button", { name: "On a schedule" }));
      const expr = screen.getByLabelText("Cron expression");
      await userEvent.clear(expr);
      await userEvent.type(expr, "every monday");
      expect(screen.getByText(/A cron expression has five fields/)).toBeInTheDocument();
      await userEvent.click(screen.getByRole("button", { name: "Create routine" }));
      expect(mockedCreate).not.toHaveBeenCalled();
    });

    it("keeps the dialog open and explains a cap refusal", async () => {
      const { ApiError } = await import("../lib/api");
      state.payload = { jobs: [job()] };
      mockedCreate.mockRejectedValue(
        new ApiError(409, "agent already has 10 active scheduled jobs", { error: { code: "too_many_active_jobs" } }),
      );
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: /New routine/ }));
      await userEvent.type(screen.getByLabelText("Instructions"), "one more");
      await userEvent.click(screen.getByRole("button", { name: "Create routine" }));
      await waitFor(() => expect(screen.getByText(/already has as many active routines as it may/)).toBeInTheDocument());
      expect(screen.getByRole("heading", { name: "New routine" })).toBeInTheDocument();
    });
  });

  describe("editing a routine", () => {
    it("opens with the routine's values and sends only what changed", async () => {
      state.payload = { jobs: [job()] };
      mockedUpdate.mockResolvedValue(job({ message: "run the weekly report" }));
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: "Edit nightly report" }));
      expect(screen.getByRole("heading", { name: "Edit routine" })).toBeInTheDocument();
      expect(screen.getByLabelText("Name")).toHaveValue("nightly report");
      expect(screen.getByLabelText("Repeat every")).toHaveValue(1);
      expect(screen.getByText("Runs: Every hour")).toBeInTheDocument();
      const message = screen.getByLabelText("Instructions");
      await userEvent.clear(message);
      await userEvent.type(message, "run the weekly report");
      await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await waitFor(() =>
        expect(mockedUpdate).toHaveBeenCalledWith("tok", "ag-1", "job-00000001", { message: "run the weekly report" }),
      );
      await waitFor(() => expect(screen.getByText("Saved nightly report.")).toBeInTheDocument());
    });

    it("sends a new interval as a schedule change", async () => {
      state.payload = { jobs: [job()] };
      mockedUpdate.mockResolvedValue(job());
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: "Edit nightly report" }));
      const count = screen.getByLabelText("Repeat every");
      await userEvent.clear(count);
      await userEvent.type(count, "6");
      await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await waitFor(() =>
        expect(mockedUpdate).toHaveBeenCalledWith("tok", "ag-1", "job-00000001", {
          schedule: { kind: "every", interval_seconds: 21600 },
        }),
      );
    });

    it("closes without a request when nothing changed", async () => {
      state.payload = { jobs: [job()] };
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: "Edit nightly report" }));
      await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await waitFor(() => expect(screen.queryByRole("heading", { name: "Edit routine" })).not.toBeInTheDocument());
      expect(mockedUpdate).not.toHaveBeenCalled();
    });

    it("renames a finished one-off without resending its past time", async () => {
      state.payload = {
        jobs: [job({ enabled: false, schedule_kind: "at", schedule_spec: { at: "2020-01-01T00:00:00Z" } })],
      };
      mockedUpdate.mockResolvedValue(job());
      render(<AgentScheduledJobsPanel agentId="ag-1" />);
      await userEvent.click(screen.getByRole("button", { name: "Edit nightly report" }));
      expect(screen.getByText(/Saving does not switch on/)).toBeInTheDocument();
      const name = screen.getByLabelText("Name");
      await userEvent.clear(name);
      await userEvent.type(name, "old reminder");
      await userEvent.click(screen.getByRole("button", { name: "Save changes" }));
      await waitFor(() =>
        expect(mockedUpdate).toHaveBeenCalledWith("tok", "ag-1", "job-00000001", { title: "old reminder" }),
      );
    });
  });
});
