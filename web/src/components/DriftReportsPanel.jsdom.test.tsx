// S-353: jsdom behaviour tests for the Configuration drift panel —
// empty state, populated status table (drifted chip + host list,
// in-sync chip), summary line, error surfacing, and the refresh button
// round-trip. useApi is mocked so the component contract (what it
// renders for each API state) is locked independently of transport.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

import type { DriftReportRow, DriftReportsResponse } from "../lib/driftReports";

const state = vi.hoisted(() => ({
  data: null as unknown,
  loading: false,
  error: "",
  refresh: vi.fn(),
}));

vi.mock("../lib/useApi", () => ({
  useApi: () => ({
    data: state.data,
    loading: state.loading,
    error: state.error,
    refresh: state.refresh,
  }),
}));

import { DriftReportsPanel } from "./DriftReportsPanel";

function row(overrides: Partial<DriftReportRow> = {}): DriftReportRow {
  return {
    id: "r-1",
    resource_id: "res-1",
    resource_name: "web-servers",
    host_group: "web",
    playbook: "site.yml",
    git_rev: "0123456789abcdef0123456789abcdef01234567",
    checked_at: "2026-12-11T02:00:00Z",
    drifted_hosts: [],
    in_sync: true,
    ...overrides,
  };
}

function payload(latest: DriftReportRow[], recent = latest): DriftReportsResponse {
  return { latest, recent, history_limit: 50 };
}

beforeEach(() => {
  state.data = null;
  state.loading = false;
  state.error = "";
  state.refresh = vi.fn();
});

describe("DriftReportsPanel", () => {
  it("shows the empty state when there are no reports", async () => {
    state.data = payload([]);
    render(<DriftReportsPanel />);
    expect(await screen.findByTestId("drift-empty-state")).toHaveTextContent("No drift reports yet");
  });

  it("shows a loading line before the first payload", () => {
    state.loading = true;
    render(<DriftReportsPanel />);
    expect(screen.getByText(/Loading drift reports/)).toBeInTheDocument();
  });

  it("surfaces fetch errors loudly", async () => {
    state.error = "403 forbidden";
    render(<DriftReportsPanel />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Drift reports unavailable: 403 forbidden");
  });

  it("renders one row per resource × host group with chips and hosts", async () => {
    state.data = payload([
      row({ id: "a", host_group: "db", in_sync: false, drifted_hosts: ["db1", "db2"] }),
      row({ id: "b", host_group: "web", in_sync: true }),
    ]);
    render(<DriftReportsPanel />);

    expect(await screen.findByText("db1, db2")).toBeInTheDocument();
    expect(screen.getByText("drifted")).toHaveClass("chip-error");
    expect(screen.getByText("in sync")).toHaveClass("chip-idle");
    expect(screen.getAllByText("web-servers")).toHaveLength(2);
    expect(screen.getAllByText("site.yml @ 0123456")).toHaveLength(2);
    expect(screen.getByTestId("drift-summary")).toHaveTextContent("1 of 2 resource / host-group check(s) drifted.");
  });

  it("says all in sync when nothing drifted", async () => {
    state.data = payload([row({ id: "b" })]);
    render(<DriftReportsPanel />);
    expect(await screen.findByTestId("drift-summary")).toHaveTextContent(
      "All 1 resource / host-group check(s) in sync.",
    );
    expect(screen.queryByText("drifted")).not.toBeInTheDocument();
  });

  it("refresh button re-runs the fetch", async () => {
    state.data = payload([]);
    render(<DriftReportsPanel />);
    await userEvent.click(await screen.findByRole("button", { name: "Refresh" }));
    await waitFor(() => expect(state.refresh).toHaveBeenCalledTimes(1));
  });
});
