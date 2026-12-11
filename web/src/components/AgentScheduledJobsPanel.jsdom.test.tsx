// S-348: jsdom behaviour tests for AgentScheduledJobsPanel. Covers:
// error/empty states, row rendering (active/paused/auto-disabled,
// schedule labels, next/last fire), pause/resume round-trips with note
// + refresh, ApiError failure note, and the delete confirm flow.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  payload: null as unknown,
  error: "",
  refresh: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token" }),
}));

vi.mock("../lib/useApi", () => ({
  useApi: () => ({
    data: state.payload,
    loading: false,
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
  };
});

import {
  deleteScheduledJob,
  pauseScheduledJob,
  resumeScheduledJob,
  type ScheduledJob,
} from "../lib/scheduledJobs";
import { AgentScheduledJobsPanel } from "./AgentScheduledJobsPanel";

const mockedPause = vi.mocked(pauseScheduledJob);
const mockedResume = vi.mocked(resumeScheduledJob);
const mockedDelete = vi.mocked(deleteScheduledJob);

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
  state.error = "";
  state.refresh.mockReset();
  mockedPause.mockReset();
  mockedResume.mockReset();
  mockedDelete.mockReset();
});

describe("AgentScheduledJobsPanel", () => {
  it("shows the unavailable note on error", () => {
    state.error = "403 forbidden";
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByText(/Scheduled jobs unavailable: 403 forbidden/)).toBeInTheDocument();
  });

  it("shows the empty state when there are no jobs", () => {
    state.payload = { jobs: [] };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByText(/No scheduled jobs/)).toBeInTheDocument();
  });

  it("renders active, paused and auto-disabled rows with their controls", () => {
    state.payload = {
      jobs: [
        job(),
        job({ id: "job-paused0", title: "weekly tidy", enabled: false }),
        job({
          id: "job-auto000",
          title: "broken thing",
          enabled: false,
          disabled_reason: "auto-disabled after 5 consecutive failures: boom",
        }),
      ],
    };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    expect(screen.getByText("nightly report")).toBeInTheDocument();
    expect(screen.getAllByText("every 1h")).toHaveLength(3);
    expect(screen.getByRole("button", { name: "Pause" })).toBeInTheDocument();
    expect(screen.getAllByRole("button", { name: "Resume" })).toHaveLength(2);
    expect(screen.getByText(/paused by owner/)).toBeInTheDocument();
    expect(screen.getByText(/auto-disabled · auto-disabled after 5/)).toBeInTheDocument();
    expect(screen.getAllByText("never fired")).toHaveLength(3);
  });

  it("pauses a job and refreshes", async () => {
    state.payload = { jobs: [job()] };
    mockedPause.mockResolvedValue(job({ enabled: false }));
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("button", { name: "Pause" }));
    await waitFor(() => expect(mockedPause).toHaveBeenCalledWith("tok", "ag-1", "job-00000001"));
    await waitFor(() => expect(screen.getByText(/Paused nightly report/)).toBeInTheDocument());
    expect(state.refresh).toHaveBeenCalled();
  });

  it("resumes a paused job", async () => {
    state.payload = { jobs: [job({ enabled: false })] };
    mockedResume.mockResolvedValue(job());
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("button", { name: "Resume" }));
    await waitFor(() => expect(mockedResume).toHaveBeenCalledWith("tok", "ag-1", "job-00000001"));
    await waitFor(() => expect(screen.getByText(/Resumed nightly report/)).toBeInTheDocument());
  });

  it("surfaces a failed pause with the API error message", async () => {
    const { ApiError } = await import("../lib/api");
    state.payload = { jobs: [job()] };
    mockedPause.mockRejectedValue(new ApiError(409, "agent already has 10 active scheduled jobs"));
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("button", { name: "Pause" }));
    await waitFor(() =>
      expect(screen.getByText(/Pause failed: agent already has 10 active scheduled jobs/)).toBeInTheDocument(),
    );
  });

  it("deletes only after confirmation", async () => {
    state.payload = { jobs: [job()] };
    mockedDelete.mockResolvedValue(undefined);
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    // Dialog open, nothing deleted yet. The dialog's confirm button
    // shares the label, so target the last match (the modal's).
    expect(screen.getByText("Delete scheduled job")).toBeInTheDocument();
    expect(mockedDelete).not.toHaveBeenCalled();
    const deleteButtons = screen.getAllByRole("button", { name: "Delete" });
    await userEvent.click(deleteButtons[deleteButtons.length - 1]);
    await waitFor(() => expect(mockedDelete).toHaveBeenCalledWith("tok", "ag-1", "job-00000001"));
    await waitFor(() => expect(screen.getByText(/Deleted nightly report/)).toBeInTheDocument());
  });

  it("cancels the delete without calling the API", async () => {
    state.payload = { jobs: [job()] };
    render(<AgentScheduledJobsPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    const cancel = screen.getByRole("button", { name: /cancel/i });
    await userEvent.click(cancel);
    expect(mockedDelete).not.toHaveBeenCalled();
  });
});
