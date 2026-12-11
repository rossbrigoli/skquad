// S-354: wake-latency client helpers.
import { describe, expect, it, vi } from "vitest";
import {
  fetchWakeLatency,
  formatDurationMs,
  latestWakePerAgent,
  wakeLatencyPath,
  type WakeLatencyEvent,
} from "./wakeLatency";

vi.mock("./api", () => ({
  apiGet: vi.fn(),
}));

import { apiGet } from "./api";

function event(id: string, agentId: string, overrides: Partial<WakeLatencyEvent> = {}): WakeLatencyEvent {
  return {
    id,
    agent_id: agentId,
    squad_id: "sq1",
    wake_requested_at: "2026-12-11T00:00:00Z",
    cr_applied_at: "2026-12-11T00:00:01Z",
    container_started_at: "2026-12-11T00:00:04Z",
    claimed_at: "2026-12-11T00:00:05Z",
    queue_ms: 100,
    scaleup_ms: 3000,
    claim_delay_ms: 1000,
    e2e_ms: 4200,
    cold_start: true,
    ...overrides,
  };
}

describe("formatDurationMs", () => {
  it("renders sub-second latencies in ms", () => {
    expect(formatDurationMs(0)).toBe("0ms");
    expect(formatDurationMs(850)).toBe("850ms");
    expect(formatDurationMs(999.6)).toBe("1000ms");
  });
  it("renders seconds with one decimal below a minute", () => {
    expect(formatDurationMs(1000)).toBe("1.0s");
    expect(formatDurationMs(4200)).toBe("4.2s");
    expect(formatDurationMs(59_900)).toBe("59.9s");
  });
  it("renders minutes above a minute", () => {
    expect(formatDurationMs(60_000)).toBe("1m");
    expect(formatDurationMs(75_500)).toBe("1m 16s");
  });
  it("renders a dash for nonsense input", () => {
    expect(formatDurationMs(-1)).toBe("—");
    expect(formatDurationMs(Number.NaN)).toBe("—");
  });
});

describe("latestWakePerAgent", () => {
  it("keeps only the newest event per agent, preserving order", () => {
    const events = [
      event("e1", "agent-b"),
      event("e2", "agent-a"),
      event("e3", "agent-b"), // older wake for b — dropped
      event("e4", "agent-c"),
      event("e5", "agent-a"), // older wake for a — dropped
    ];
    expect(latestWakePerAgent(events).map((e) => e.id)).toEqual(["e1", "e2", "e4"]);
  });
  it("returns an empty list for no events", () => {
    expect(latestWakePerAgent([])).toEqual([]);
  });
});

describe("wakeLatencyPath / fetchWakeLatency", () => {
  it("builds the compact-limit path", () => {
    expect(wakeLatencyPath("sq1")).toBe("/squads/sq1/wake-latency?limit=50");
  });
  it("fetches through apiGet (proxy-aware transport)", async () => {
    const fake = { since: "", events: [], summary: {} };
    vi.mocked(apiGet).mockResolvedValue(fake);
    await expect(fetchWakeLatency("sq1", "tok")).resolves.toBe(fake);
    expect(apiGet).toHaveBeenCalledWith("/squads/sq1/wake-latency?limit=50", "tok");
  });
});
