// S-354: jsdom tests for the squad overview Wake latency panel —
// populated rows (per-agent latest wake), empty state, and the
// owner/admin-only error degradation.
import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  state: { data: null as unknown, loading: false, error: "" },
}));

vi.mock("../lib/useApi", () => ({
  useApi: () => ({
    data: env.state.data,
    loading: env.state.loading,
    error: env.state.error,
    refresh: vi.fn(),
  }),
}));

import { WakeLatencyPanel } from "./WakeLatencyPanel";
import type { WakeLatencyResponse } from "../lib/wakeLatency";

const agentName = (id?: string) => (id === "ag1" ? "worker" : id ?? "?");

function payload(): WakeLatencyResponse {
  return {
    since: "2026-12-04T00:00:00Z",
    events: [
      {
        id: "e1",
        agent_id: "ag1",
        squad_id: "sq1",
        wake_requested_at: "2026-12-11T03:00:00Z",
        cr_applied_at: "2026-12-11T03:00:01Z",
        container_started_at: "2026-12-11T03:00:04Z",
        claimed_at: "2026-12-11T03:00:05Z",
        queue_ms: 100,
        scaleup_ms: 3000,
        claim_delay_ms: 1000,
        e2e_ms: 4200,
        cold_start: true,
      },
      {
        id: "e2",
        agent_id: "ag2",
        squad_id: "sq1",
        wake_requested_at: "2026-12-11T02:00:00Z",
        cr_applied_at: "2026-12-11T02:00:00Z",
        container_started_at: "2026-12-11T02:00:01Z",
        claimed_at: "2026-12-11T02:00:01Z",
        queue_ms: 50,
        scaleup_ms: 200,
        claim_delay_ms: 500,
        e2e_ms: 750,
        cold_start: false,
      },
    ],
    summary: {
      count: 42,
      cold_starts: 12,
      p50_e2e_ms: 3000,
      p95_e2e_ms: 18_000,
      p99_e2e_ms: 19_000,
      max_e2e_ms: 19_500,
      p95_queue_ms: 200,
      p95_scaleup_ms: 9_000,
      p95_claim_delay_ms: 2_000,
      slo_target_ms: 20_000,
      slo_met: true,
    },
  };
}

describe("WakeLatencyPanel", () => {
  it("renders per-agent latest wakes and the SLO summary", () => {
    env.state = { data: payload(), loading: false, error: "" };
    render(<WakeLatencyPanel squadId="sq1" agentName={agentName} />);

    expect(screen.getByText("worker")).toBeInTheDocument();
    expect(screen.getByText(/4\.2s · cold start/)).toBeInTheDocument();
    expect(screen.getByText(/750ms · warm/)).toBeInTheDocument();
    expect(screen.getByText(/p95 18\.0s of 20\.0s target · 42 wakes · 12 cold · SLO met/)).toBeInTheDocument();
  });

  it("shows the empty state when there are no samples", () => {
    env.state = {
      data: { since: "", events: [], summary: { count: 0, cold_starts: 0, p50_e2e_ms: 0, p95_e2e_ms: 0, p99_e2e_ms: 0, max_e2e_ms: 0, p95_queue_ms: 0, p95_scaleup_ms: 0, p95_claim_delay_ms: 0, slo_target_ms: 20_000, slo_met: true } },
      loading: false,
      error: "",
    };
    render(<WakeLatencyPanel squadId="sq1" agentName={agentName} />);
    expect(screen.getByText("No wakes recorded yet")).toBeInTheDocument();
  });

  it("degrades to a quiet note on error (403 for non-owners)", () => {
    env.state = { data: null, loading: false, error: "forbidden" };
    render(<WakeLatencyPanel squadId="sq1" agentName={agentName} />);
    expect(screen.getByText(/Wake latency unavailable — owner and platform admins only/)).toBeInTheDocument();
  });

  it("shows a loading line while fetching", () => {
    env.state = { data: null, loading: true, error: "" };
    render(<WakeLatencyPanel squadId="sq1" agentName={agentName} />);
    expect(screen.getByText("Loading…")).toBeInTheDocument();
  });
});
