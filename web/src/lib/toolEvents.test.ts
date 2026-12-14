import { describe, expect, it } from "vitest";
import type { TaskToolEvents, ToolEvent, ToolEventsExecution } from "./api";
import { eventSummary, missingCount, toolEventsBadge, worstExecution } from "./toolEvents";

function exec(id: string, status: ToolEventsExecution["tool_events_status"]): ToolEventsExecution {
  return { execution_id: id, agent_id: "a1", execution_status: "completed", started_at: "2026-12-14T00:00:00Z", tool_events_status: status };
}

function read(over: Partial<TaskToolEvents>): TaskToolEvents {
  return {
    executions: [],
    status: "complete",
    reasons: [],
    missing_ranges: [],
    received: 0,
    calls: 0,
    abandoned: 0,
    invalid: 0,
    events: [],
    ...over,
  };
}

describe("worstExecution", () => {
  it("is null when the task never ran", () => {
    expect(worstExecution([])).toBeNull();
  });

  it("picks gap over not_reported over pending over complete, latest on a tie", () => {
    expect(worstExecution([exec("x1", "complete"), exec("x2", "gap")])?.execution_id).toBe("x2");
    expect(worstExecution([exec("x1", "pending"), exec("x2", "not_reported")])?.execution_id).toBe("x2");
    expect(worstExecution([exec("x1", "complete"), exec("x2", "pending")])?.execution_id).toBe("x2");
    expect(worstExecution([exec("x1", "gap"), exec("x2", "gap")])?.execution_id).toBe("x1");
    expect(worstExecution([exec("x1", "complete"), exec("x2", "complete")])?.execution_id).toBe("x1");
  });
});

describe("toolEventsBadge", () => {
  it("counts recorded calls", () => {
    expect(toolEventsBadge(read({ status: "complete", calls: 37 }), false)).toMatchObject({ label: "37 tool calls recorded", chip: "chip-done" });
    expect(toolEventsBadge(read({ status: "complete", calls: 1 }), false).label).toBe("1 tool call recorded");
  });

  it("names the gap", () => {
    const missing = toolEventsBadge(read({ status: "gap", reasons: ["missing_seq", "missing_close"], missing_ranges: [{ from: 3, to: 4 }, { from: 9, to: 9 }] }), false);
    expect(missing.label).toBe("Gap: 3 missing");
    expect(missing.chip).toBe("chip-error");
    expect(missing.title).toContain("events 3–4, 9 never arrived; the runtime stopped before it closed the record");
    expect(toolEventsBadge(read({ status: "gap", reasons: ["missing_seq"] }), false).label).toBe("Gap: events missing");
    expect(toolEventsBadge(read({ status: "gap", reasons: ["missing_seq"] }), false).title).toContain("some events never arrived");
    expect(toolEventsBadge(read({ status: "gap", reasons: ["missing_close"] }), false).label).toBe("Gap: runtime stopped before the close");
    expect(toolEventsBadge(read({ status: "gap", reasons: ["post_close_activity"] }), false).label).toBe("Gap: activity after the close");
    const cap = toolEventsBadge(read({ status: "gap", reasons: ["seq_cap"] }), false);
    expect(cap.label).toBe("Gap: more calls than the record holds");
    expect(cap.title).toContain("more calls than the record holds");
    const odd = toolEventsBadge(read({ status: "gap", reasons: ["new_reason"] }), false);
    expect(odd.label).toBe("Gap in the record");
    expect(odd.title).toContain("new reason");
    expect(toolEventsBadge(read({ status: "gap", reasons: [] }), false).label).toBe("Gap in the record");
  });

  it("says when the record is still open or absent", () => {
    expect(toolEventsBadge(read({ status: "pending", calls: 2 }), false)).toMatchObject({ label: "2 tool calls so far", chip: "chip-pending" });
    expect(toolEventsBadge(read({ status: "not_reported" }), false)).toMatchObject({
      label: "Not recorded (older runtime or recording off)",
      chip: "chip-idle",
    });
  });

  it("marks an earlier attempt", () => {
    expect(toolEventsBadge(read({ status: "gap", reasons: ["missing_close"] }), true).label).toBe(
      "Gap: runtime stopped before the close (earlier attempt)",
    );
  });
});

describe("missingCount", () => {
  it("sums inclusive ranges and ignores reversed ones", () => {
    expect(missingCount([{ from: 1, to: 1 }, { from: 5, to: 8 }, { from: 9, to: 2 }])).toBe(5);
  });
});

describe("eventSummary", () => {
  const base: ToolEvent = { execution_id: "x1", seq: 4, kind: "call", origin: "task_subagent", fields: {}, received_at: "2026-12-14T00:00:00Z" };

  it("shows the tool, outcome, duration and allowlisted fields", () => {
    expect(eventSummary({ ...base, tool: "exec", ok: true, duration_ms: 12, fields: { argv0: "git", cmd_bytes: 40, nested: { a: 1 }, nothing: null } })).toEqual({
      title: "#4 call · exec",
      meta: "task subagent · ok · 12 ms · argv0=git · cmd_bytes=40",
    });
  });

  it("shows failures and bare events", () => {
    expect(eventSummary({ ...base, tool: "write", ok: false, error_class: "timeout" }).meta).toBe("task subagent · failed (timeout)");
    expect(eventSummary({ ...base, tool: "write", ok: false }).meta).toBe("task subagent · failed");
    expect(eventSummary({ ...base, kind: "open", origin: "", fields: null })).toEqual({ title: "#4 open", meta: "" });
  });
});
