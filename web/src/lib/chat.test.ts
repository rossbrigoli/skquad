import { describe, expect, it } from "vitest";
import type { Message } from "./api";
import {
  placeByTime,
  agentTurnPending,
  stripStatusMarker,
  subagentTask,
  subagentTimeline,
  taskMarkerLabel,
  taskMarkerViews,
  taskRunState,
  chatContextTokens,
  chatToolCalls,
  CHAT_TURN_LOCK_MS,
  formatContextTokens,
  isInterimChatReply,
  isTurnErrorMessage,
  parseSubagent,
  prettyToolArgs,
  sortChatMessages,
  subagentSummary,
  summarizeToolArgs,
  truncateText,
  chatTaskId,
  chatTaskLifecycle,
  chatQueue,
  inAnswerOrder,
} from "./chat";

function message(overrides: Partial<Message> = {}): Message {
  return {
    id: "m-1",
    from_type: "user",
    from_id: "u-1",
    to_agent_id: "a-1",
    squad_id: "s-1",
    type: "consult",
    status: "pending",
    created_at: "2026-09-25T00:00:00Z",
    ...overrides,
  };
}

// S-265: the runtime posts a terminal closure with payload.turn_error
// when the LLM call fails — renderers key the error styling off this.
describe("isTurnErrorMessage", () => {
  it("is true for an agent message flagged turn_error", () => {
    expect(
      isTurnErrorMessage(message({ from_type: "agent", payload: { message: "failed", turn_error: true } })),
    ).toBe(true);
  });

  it("is false for user messages, missing payloads, and non-true flags", () => {
    expect(isTurnErrorMessage(message({ from_type: "user", payload: { turn_error: true } }))).toBe(false);
    expect(isTurnErrorMessage(message({ from_type: "agent" }))).toBe(false);
    expect(isTurnErrorMessage(message({ from_type: "agent", payload: { message: "ok" } }))).toBe(false);
    expect(isTurnErrorMessage(message({ from_type: "agent", payload: { turn_error: "yes" } }))).toBe(false);
    expect(isTurnErrorMessage(message({ from_type: "agent", payload: { interim: true } }))).toBe(false);
  });
});

describe("sortChatMessages", () => {
  it("sorts chronologically (oldest first)", () => {
    const msgs = [
      message({ id: "c", created_at: "2026-09-25T03:00:00Z" }),
      message({ id: "a", created_at: "2026-09-25T01:00:00Z" }),
      message({ id: "b", created_at: "2026-09-25T02:00:00Z" }),
    ];
    expect(sortChatMessages(msgs).map((m) => m.id)).toEqual(["a", "b", "c"]);
  });

  it("does not mutate the input array", () => {
    const msgs = [
      message({ id: "c" }),
      message({ id: "a", created_at: "2026-01-01T00:00:00Z" }),
    ];
    const original = [...msgs];
    sortChatMessages(msgs);
    expect(msgs).toEqual(original);
  });

  it("tolerates missing created_at", () => {
    const msgs = [
      message({ id: "x", created_at: undefined }),
      message({ id: "y", created_at: "2026-01-01T00:00:00Z" }),
    ];
    expect(sortChatMessages(msgs).map((m) => m.id)).toEqual(["x", "y"]);
  });
});

describe("chatToolCalls", () => {
  it("parses well-formed tool calls", () => {
    const msg = message({
      from_type: "agent",
      payload: {
        message: "done",
        tool_calls: [
          { name: "echo", arguments: { message: "hi" }, ok: true, result: "echo: hi" },
        ],
      },
    });
    expect(chatToolCalls(msg)).toEqual([
      { name: "echo", arguments: { message: "hi" }, ok: true, result: "echo: hi" },
    ]);
  });

  it("returns empty for missing or non-array payloads", () => {
    expect(chatToolCalls(message({ payload: undefined }))).toEqual([]);
    expect(chatToolCalls(message({ payload: { tool_calls: "nope" } }))).toEqual([]);
    expect(chatToolCalls(message({ payload: {} }))).toEqual([]);
  });

  it("skips malformed entries without throwing", () => {
    const msg = message({
      payload: { tool_calls: [null, 42, "string", [], { name: "ok" }] },
    });
    const calls = chatToolCalls(msg);
    expect(calls).toHaveLength(1);
    expect(calls[0]).toEqual({ name: "ok", arguments: {}, ok: true, result: "" });
  });

  it("defaults blank names to 'tool' and marks ok:false only when explicitly false", () => {
    const msg = message({
      payload: {
        tool_calls: [
          { name: "  ", arguments: { a: 1 }, ok: false, result: "boom" },
          { name: "fine", ok: "yes" },
        ],
      },
    });
    const calls = chatToolCalls(msg);
    expect(calls[0].name).toBe("tool");
    expect(calls[0].ok).toBe(false);
    expect(calls[1].ok).toBe(true);
  });
});

describe("chatContextTokens", () => {
  it("returns the newest agent reply's context_tokens", () => {
    const msgs = [
      message({ id: "u1", from_type: "user", created_at: "2026-09-25T01:00:00Z" }),
      message({
        id: "a1",
        from_type: "agent",
        created_at: "2026-09-25T01:00:10Z",
        payload: { message: "first", context_tokens: 100 },
      }),
      message({
        id: "a2",
        from_type: "agent",
        created_at: "2026-09-25T02:00:00Z",
        payload: { message: "second", context_tokens: 2500 },
      }),
    ];
    expect(chatContextTokens(msgs)).toBe(2500);
  });

  it("ignores user messages even when newer", () => {
    const msgs = [
      message({
        id: "a1",
        from_type: "agent",
        created_at: "2026-09-25T01:00:00Z",
        payload: { context_tokens: 300 },
      }),
      message({
        id: "u2",
        from_type: "user",
        created_at: "2026-09-25T05:00:00Z",
        payload: { context_tokens: 9999 },
      }),
    ];
    expect(chatContextTokens(msgs)).toBe(300);
  });

  it("returns null when no agent message carries usable tokens", () => {
    expect(chatContextTokens([])).toBeNull();
    expect(chatContextTokens([message({ from_type: "agent", payload: {} })])).toBeNull();
    expect(
      chatContextTokens([
        message({ from_type: "agent", payload: { context_tokens: "many" } }),
      ]),
    ).toBeNull();
    expect(
      chatContextTokens([message({ from_type: "agent", payload: { context_tokens: -1 } })]),
    ).toBeNull();
    expect(
      chatContextTokens([
        message({ from_type: "agent", payload: { context_tokens: Number.NaN } }),
      ]),
    ).toBeNull();
  });

  it("accepts zero (a tiny context is still a context)", () => {
    expect(
      chatContextTokens([message({ from_type: "agent", payload: { context_tokens: 0 } })]),
    ).toBe(0);
  });
});

describe("truncateText", () => {
  it("leaves short text alone", () => {
    expect(truncateText("hello", 10)).toBe("hello");
  });

  it("truncates with an ellipsis", () => {
    expect(truncateText("hello world", 5)).toBe("hello…");
  });

  it("non-positive max returns the value unchanged", () => {
    expect(truncateText("hello", 0)).toBe("hello");
  });
});

describe("summarizeToolArgs", () => {
  it("renders compact JSON", () => {
    expect(summarizeToolArgs({ message: "hi" })).toBe('{"message":"hi"}');
  });

  it("returns empty string for empty objects / null", () => {
    expect(summarizeToolArgs({})).toBe("");
    expect(summarizeToolArgs(null)).toBe("");
  });

  it("collapses whitespace and truncates long strings", () => {
    const summary = summarizeToolArgs({ q: "a   b\n\tc".padEnd(200, "z") }, 20);
    expect(summary.length).toBeLessThanOrEqual(21); // 20 chars + ellipsis
    expect(summary.endsWith("…")).toBe(true);
  });

  it("handles circular structures without throwing", () => {
    const circular: Record<string, unknown> = {};
    circular.self = circular;
    expect(() => summarizeToolArgs(circular)).not.toThrow();
  });
});

describe("prettyToolArgs", () => {
  it("pretty-prints JSON with indentation", () => {
    expect(prettyToolArgs({ a: 1 })).toBe('{\n  "a": 1\n}');
  });

  it("bounds very large payloads", () => {
    const big = { data: "x".repeat(5000) };
    expect(prettyToolArgs(big, 100).length).toBeLessThanOrEqual(101);
  });
});

describe("formatContextTokens", () => {
  it("groups thousands", () => {
    expect(formatContextTokens(1234567)).toBe("1,234,567");
  });
});

describe("agentTurnPending", () => {
  const now = Date.parse("2026-09-28T00:05:00Z");

  it("is false for an empty thread", () => {
    expect(agentTurnPending([], now)).toBe(false);
  });

  it("is false when the newest message is from the agent", () => {
    const msgs = [
      message({ id: "u1", from_type: "user", created_at: "2026-09-28T00:01:00Z" }),
      message({ id: "a1", from_type: "agent", created_at: "2026-09-28T00:02:00Z" }),
    ];
    expect(agentTurnPending(msgs, now)).toBe(false);
  });

  it("is true when the newest message is a recent user message", () => {
    const msgs = [
      message({ id: "a0", from_type: "agent", created_at: "2026-09-28T00:00:00Z" }),
      message({ id: "u1", from_type: "user", created_at: "2026-09-28T00:04:30Z" }),
    ];
    expect(agentTurnPending(msgs, now)).toBe(true);
  });

  it("expires once the user message is older than the lock window", () => {
    const msgs = [
      message({ id: "u1", from_type: "user", created_at: "2026-09-28T00:00:00Z" }),
    ];
    // 5 minutes after send = lock released (crashed-agent escape hatch).
    expect(agentTurnPending(msgs, now, CHAT_TURN_LOCK_MS)).toBe(false);
    // Just inside the window it stays locked.
    expect(agentTurnPending(msgs, now - 1000, CHAT_TURN_LOCK_MS)).toBe(true);
  });

  it("is false for missing or unparseable timestamps", () => {
    expect(agentTurnPending([message({ created_at: undefined })], now)).toBe(false);
    expect(agentTurnPending([message({ created_at: "not-a-date" })], now)).toBe(false);
  });

  // S-175: a cancelled turn must not keep the composer locked.
  it("is false when the newest user message was cancelled", () => {
    const msgs = [
      message({ id: "a0", from_type: "agent", created_at: "2026-09-28T00:00:00Z" }),
      message({ id: "u1", from_type: "user", status: "cancelled", created_at: "2026-09-28T00:04:30Z" }),
    ];
    expect(agentTurnPending(msgs, now)).toBe(false);
  });

  it("is false when the newest user message is dead or expired", () => {
    expect(
      agentTurnPending([message({ from_type: "user", status: "dead", created_at: "2026-09-28T00:04:30Z" })], now),
    ).toBe(false);
    expect(
      agentTurnPending([message({ from_type: "user", status: "expired", created_at: "2026-09-28T00:04:30Z" })], now),
    ).toBe(false);
  });

  it("stays true for pending/delivered user messages inside the window", () => {
    expect(
      agentTurnPending([message({ from_type: "user", status: "pending", created_at: "2026-09-28T00:04:30Z" })], now),
    ).toBe(true);
    expect(
      agentTurnPending([message({ from_type: "user", status: "delivered", created_at: "2026-09-28T00:04:30Z" })], now),
    ).toBe(true);
  });

  // S-262: multi-message turns — an interim progress reply does NOT end
  // the turn; the indicator/lock must survive the first agent chunk.
  it("is true when the newest message is a recent interim agent reply", () => {
    const msgs = [
      message({ id: "u1", from_type: "user", created_at: "2026-09-28T00:01:00Z" }),
      message({
        id: "a1",
        from_type: "agent",
        status: "sent",
        created_at: "2026-09-28T00:04:30Z",
        payload: { message: "still working…", interim: true },
      }),
    ];
    expect(agentTurnPending(msgs, now)).toBe(true);
  });

  it("releases the interim-reply lock once the interim note is older than the window", () => {
    const msgs = [
      message({
        id: "a1",
        from_type: "agent",
        status: "sent",
        created_at: "2026-09-28T00:00:00Z",
        payload: { message: "still working…", interim: true },
      }),
    ];
    // Dropped final reply: expires from the interim message like the user case.
    expect(agentTurnPending(msgs, now, CHAT_TURN_LOCK_MS)).toBe(false);
    expect(agentTurnPending(msgs, now - 1000, CHAT_TURN_LOCK_MS)).toBe(true);
  });

  it("is false when the newest agent reply is the turn_error closure", () => {
    const msgs = [
      message({ id: "u1", from_type: "user", created_at: "2026-09-28T00:01:00Z" }),
      message({
        id: "a1",
        from_type: "agent",
        status: "sent",
        created_at: "2026-09-28T00:04:50Z",
        payload: { message: "couldn't finish", turn_error: true },
      }),
    ];
    expect(agentTurnPending(msgs, now)).toBe(false);
  });

  it("releases when a newest interim agent reply is dead or cancelled", () => {
    const base = {
      from_type: "agent",
      created_at: "2026-09-28T00:04:30Z",
      payload: { message: "still working…", interim: true },
    };
    expect(agentTurnPending([message({ ...base, status: "dead" })], now)).toBe(false);
    expect(agentTurnPending([message({ ...base, status: "cancelled" })], now)).toBe(false);
  });

  it("re-pends from the newest interim when multiple interim replies exist", () => {
    const msgs = [
      message({
        id: "a1",
        from_type: "agent",
        status: "sent",
        created_at: "2026-09-28T00:00:30Z",
        payload: { message: "first progress note", interim: true },
      }),
      message({
        id: "a2",
        from_type: "agent",
        status: "sent",
        created_at: "2026-09-28T00:04:50Z",
        payload: { message: "second progress note", interim: true },
      }),
    ];
    // The later interim refreshes the window even though the first is stale.
    expect(agentTurnPending(msgs, now)).toBe(true);
  });
});

describe("isInterimChatReply", () => {
  it("is true only for agent messages with payload.interim === true", () => {
    expect(isInterimChatReply(message({ from_type: "agent", payload: { interim: true } }))).toBe(true);
    expect(isInterimChatReply(message({ from_type: "agent", payload: { message: "hi" } }))).toBe(false);
    expect(isInterimChatReply(message({ from_type: "agent", payload: undefined }))).toBe(false);
    expect(isInterimChatReply(message({ from_type: "agent", payload: { interim: "true" } }))).toBe(false);
    expect(isInterimChatReply(message({ from_type: "user", payload: { interim: true } }))).toBe(false);
  });
});

// S-163: subagent transparency parsing + summary.
describe("parseSubagent (S-163)", () => {
  it("parses a well-formed subagent payload", () => {
    const info = parseSubagent({
      thread: [
        { role: "user", content: "do it" },
        { role: "assistant", content: "thinking", tool_calls: [{ name: "exec", arguments: "{}" }] },
        { role: "tool", name: "exec", ok: true, content: "ran" },
      ],
      turns: 2,
      steps: ["exec"],
    });
    expect(info).not.toBeNull();
    expect(info!.turns).toBe(2);
    expect(info!.steps).toEqual(["exec"]);
    expect(info!.thread.map((e) => e.role)).toEqual(["user", "assistant", "tool"]);
    expect(info!.thread[1].tool_calls).toEqual([{ name: "exec", arguments: "{}" }]);
  });

  it("skips unknown roles and junk entries", () => {
    const info = parseSubagent({
      thread: [{ role: "banana", content: "x" }, "junk", { role: "notice", content: "dropped" }],
      turns: 1,
      steps: [],
    });
    expect(info!.thread).toEqual([{ role: "notice", content: "dropped" }]);
  });

  it("returns null for unusable payloads", () => {
    expect(parseSubagent(null)).toBeNull();
    expect(parseSubagent("nope")).toBeNull();
    expect(parseSubagent({ thread: [], steps: [] })).toBeNull();
  });

  it("chatToolCalls attaches subagent only when present", () => {
    const msg = message({
      from_type: "agent",
      payload: {
        message: "done",
        tool_calls: [
          { name: "echo", arguments: {}, ok: true, result: "e" },
          {
            name: "spawn_subagent",
            arguments: { task: "dig" },
            ok: true,
            result: "found it",
            subagent: { thread: [{ role: "user", content: "dig" }], turns: 3, steps: ["exec"] },
          },
        ],
      },
    });
    const calls = chatToolCalls(msg);
    expect(calls[0].subagent).toBeUndefined();
    expect(calls[1].subagent).toBeDefined();
    expect(calls[1].subagent!.turns).toBe(3);
  });
});

describe("subagentSummary (S-163)", () => {
  it("formats steps and turns", () => {
    expect(subagentSummary({ thread: [], turns: 4, steps: ["exec", "web_fetch", "read_file"] })).toBe(
      "3 steps (exec → web_fetch → read_file), 4 turns"
    );
  });

  it("handles singular and empty steps", () => {
    expect(subagentSummary({ thread: [], turns: 1, steps: ["exec"] })).toBe("1 step (exec), 1 turn");
    expect(subagentSummary({ thread: [], turns: 2, steps: [] })).toBe("no tool steps, 2 turns");
  });

  it("truncates long step lists", () => {
    const steps = ["a", "b", "c", "d", "e", "f", "g", "h"];
    const summary = subagentSummary({ thread: [], turns: 9, steps });
    expect(summary).toContain("8 steps");
    expect(summary).toContain("…");
  });
});

describe("chatTaskId + chatTaskLifecycle (S-301 follow-up)", () => {
  const taskMsg = (id: string, taskId: string, created: string) =>
    message({ id, payload: { message: `progress ${id}`, task_id: taskId }, created_at: created });
  const plainMsg = (id: string, created: string) =>
    message({ id, payload: { message: `chat ${id}` }, created_at: created });

  it("chatTaskId reads payload.task_id and ignores junk", () => {
    expect(chatTaskId(taskMsg("a", "t1", "2026-01-01T00:00:00Z"))).toBe("t1");
    expect(chatTaskId(plainMsg("b", "2026-01-01T00:00:01Z"))).toBeNull();
    expect(chatTaskId(message({ id: "c", payload: { task_id: 42 } }))).toBeNull();
    expect(chatTaskId(message({ id: "d", payload: { task_id: "" } }))).toBeNull();
    expect(chatTaskId(message({ id: "e" }))).toBeNull();
  });

  it("chatTaskLifecycle reads the three lifecycle markers", () => {
    for (const kind of ["started", "done", "delegated"] as const) {
      expect(chatTaskLifecycle(message({ id: "m", payload: { task_lifecycle: kind, task_id: "t1" } }))).toBe(kind);
    }
  });

  it("ordinary messages (incl. plain task-thread turns) have no lifecycle", () => {
    expect(chatTaskLifecycle(plainMsg("a", "2026-01-01T00:00:00Z"))).toBeNull();
    expect(chatTaskLifecycle(taskMsg("b", "t1", "2026-01-01T00:00:01Z"))).toBeNull();
    expect(chatTaskLifecycle(message({ id: "c", payload: { task_lifecycle: "bogus" } }))).toBeNull();
    expect(chatTaskLifecycle(message({ id: "d" }))).toBeNull();
  });
});

describe("S-416 task runs in the chat", () => {
  const marker = (id: string, task: string, kind: string, extra: Record<string, unknown> = {}) =>
    ({ id, from_type: "agent", created_at: id, payload: { task_id: task, task_lifecycle: kind, ...extra } }) as unknown as Message;

  it("draws one divider and one row per run, Done once the run finishes", () => {
    const views = taskMarkerViews([marker("1", "t", "started"), marker("2", "t", "delegated"), marker("3", "t", "done")]);
    expect(views.get("1")).toEqual({ divider: true, row: false, done: true });
    expect(views.get("2")).toEqual({ divider: false, row: true, done: true });
    expect(views.get("3")).toEqual({ divider: false, row: false, done: true });
  });

  it("puts the row at the start when no delegation follows, and keeps a re-claim separate", () => {
    const views = taskMarkerViews([marker("1", "t", "started"), marker("2", "t", "done"), marker("3", "t", "started")]);
    expect(views.get("1")).toEqual({ divider: true, row: true, done: true });
    expect(views.get("3")).toEqual({ divider: true, row: true, done: false });
  });

  it("a re-spawned task sub-agent (rework round) adds no second row", () => {
    const views = taskMarkerViews([
      marker("1", "t", "started"),
      marker("2", "t", "delegated"),
      marker("3", "t", "delegated"),
      marker("4", "t", "done"),
      marker("5", "t", "started"),
      marker("6", "t", "delegated"),
    ]);
    expect(views.get("2")).toEqual({ divider: false, row: true, done: true });
    expect(views.get("3")).toEqual({ divider: false, row: false, done: true });
    // The next run draws its own row again.
    expect(views.get("6")).toEqual({ divider: false, row: true, done: false });
  });

  it("a lone done or delegation draws both divider and row", () => {
    expect(taskMarkerViews([marker("1", "t", "done")]).get("1")).toEqual({ divider: true, row: true, done: true });
    expect(taskMarkerViews([marker("1", "t", "delegated")]).get("1")).toEqual({ divider: true, row: true, done: false });
  });

  it("labels from the board first, else from the marker", () => {
    const m = marker("1", "t", "started", { task_ref: "T-4", task_title: "old" });
    expect(taskMarkerLabel(m, { task_number: 9, title: "new" })).toEqual({ ref: "T-9", title: "new" });
    expect(taskMarkerLabel(m, undefined)).toEqual({ ref: "T-4", title: "old" });
    expect(taskMarkerLabel(marker("2", "t", "started"), undefined).title).toBe("a task no longer on the board");
  });

  it("maps task states to row chips", () => {
    expect(taskRunState("in-progress", false)).toMatchObject({ label: "Live", live: true });
    expect(taskRunState("in-progress", true).label).toBe("Done");
    expect(taskRunState("in-review", false).label).toBe("In review");
    expect(taskRunState(undefined, false).label).toBe("Ended");
  });
});

describe("S-416 subagentTimeline", () => {
  it("turns assistant turns into steps and lands tool results on their tags", () => {
    const items = subagentTimeline([
      { role: "user", content: "the brief" },
      { role: "notice", content: "[3 earlier thread entries dropped]" },
      { role: "assistant", content: " Looking. ", tool_calls: [{ name: "web_search" }, { name: "web_fetch" }] },
      { role: "tool", name: "web_search", ok: true, content: "hits" },
      { role: "tool", name: "web_fetch", ok: false, content: "403" },
      { role: "tool", name: "exec", ok: true, content: "orphan" },
    ]);
    expect(items[0]).toEqual({ kind: "notice", text: "[3 earlier thread entries dropped]" });
    expect(items[1]).toMatchObject({ kind: "step", text: "Looking." });
    const tools = items[1].kind === "step" ? items[1].tools : [];
    expect(tools.map((t) => [t.name, t.ok, t.result])).toEqual([
      ["web_search", true, "hits"],
      ["web_fetch", false, "403"],
    ]);
    // A result with no open call becomes its own step.
    expect(items[2]).toMatchObject({ kind: "step", text: "", tools: [{ name: "exec", ok: true }] });
    expect(subagentTask([{ role: "user", content: "the brief" }])).toBe("the brief");
  });
});

describe("placeByTime (ADR-0028 D5)", () => {
  const m = (id: string, created_at?: string) => ({ id, created_at }) as Message;
  const item = (id: string, created_at: string) => ({ id, created_at });

  it("puts each item before the first message created after it, the rest in tail", () => {
    const msgs = [m("a", "2026-12-16T10:00:00Z"), m("b", "2026-12-16T10:05:00Z")];
    const out = placeByTime(msgs, [
      item("late", "2026-12-16T10:09:00Z"),
      item("mid2", "2026-12-16T10:03:00Z"),
      item("mid1", "2026-12-16T10:01:00Z"),
      item("same", "2026-12-16T10:00:00Z"),
    ]);
    expect(out.before.get("a")).toBeUndefined();
    expect(out.before.get("b")?.map((i) => i.id)).toEqual(["same", "mid1", "mid2"]);
    expect(out.tail.map((i) => i.id)).toEqual(["late"]);
  });

  it("puts everything in tail with no messages, and skips undated messages", () => {
    expect(placeByTime([], [item("x", "2026-12-16T10:00:00Z")]).tail).toHaveLength(1);
    const out = placeByTime([m("u"), m("b", "2026-12-16T11:00:00Z")], [item("x", "2026-12-16T10:00:00Z")]);
    expect(out.before.get("b")?.map((i) => i.id)).toEqual(["x"]);
  });

  it("puts an item with an unreadable time in tail", () => {
    const out = placeByTime([m("a", "2026-12-16T10:00:00Z")], [item("bad", "not a time")]);
    expect(out.before.size).toBe(0);
    expect(out.tail.map((i) => i.id)).toEqual(["bad"]);
  });
});

describe("stripStatusMarker (S-474)", () => {
  it("leaves text without a marker untouched", () => {
    const text = "Done.\n\nskquad is great";
    expect(stripStatusMarker(text)).toBe(text);
  });

  it("drops the marker line in its plain, quoted, bold and code forms", () => {
    expect(stripStatusMarker("All set.\n\nskquad_status: done")).toBe("All set.");
    expect(stripStatusMarker("All set.\n\n`skquad_status: done`")).toBe("All set.");
    expect(stripStatusMarker("All set.\n> **skquad_status: blocked** waiting on keys")).toBe("All set.");
    expect(stripStatusMarker("Line one\n\nSKQUAD_STATUS: Done\n\n\n\nLine two")).toBe("Line one\n\nLine two");
  });

  it("keeps a sentence that only mentions the marker", () => {
    const text = "I will end with skquad_status: done when finished.";
    expect(stripStatusMarker(text)).toBe(text);
  });
});

// #612: messages sent while the agent works wait in line.
describe("chatQueue", () => {
  const user = (id: string, at: string, status = "pending") =>
    message({ id, from_type: "user", status, created_at: `2026-09-28T00:0${at}Z` });
  const reply = (id: string, at: string, correlation_id?: string, interim = false) =>
    message({
      id,
      from_type: "agent",
      correlation_id,
      created_at: `2026-09-28T00:0${at}Z`,
      payload: { message: id, ...(interim ? { interim: true } : {}) },
    });

  it("is empty with nothing pending", () => {
    expect(chatQueue([])).toEqual({ answering: null, queued: [] });
    expect(chatQueue([user("u1", "1:00", "delivered"), reply("a1", "2:00", "u1")])).toEqual({ answering: null, queued: [] });
  });

  it("answers the oldest pending message first; the rest wait", () => {
    const q = chatQueue([user("u3", "3:00"), user("u1", "1:00"), user("u2", "2:00")]);
    expect(q.answering?.id).toBe("u1");
    expect(q.queued.map((m) => m.id)).toEqual(["u2", "u3"]);
  });

  it("a final reply answers its message and every earlier one; interim replies do not", () => {
    const q = chatQueue([
      user("u0", "0:30"),
      user("u1", "1:00"),
      user("u2", "2:00"),
      reply("i1", "2:30", "u1", true),
      reply("a1", "3:00", "u1"),
    ]);
    expect(q.answering?.id).toBe("u2");
    expect(q.queued).toEqual([]);
  });

  it("a reply without a correlation id answers everything before it", () => {
    const q = chatQueue([user("u1", "1:00"), reply("a1", "2:00"), user("u2", "3:00")]);
    expect(q.answering?.id).toBe("u2");
  });

  it("ignores cancelled messages and replies to unknown messages", () => {
    const q = chatQueue([user("u1", "1:00", "cancelled"), user("u2", "2:00"), reply("x", "2:30", "elsewhere")]);
    expect(q.answering?.id).toBe("u2");
  });

  it("keeps the turn pending while a queued message waits after a reply", () => {
    const now = Date.parse("2026-09-28T00:05:00Z");
    const msgs = [user("u1", "1:00", "delivered"), user("u2", "2:00"), reply("a1", "3:00", "u1")];
    expect(agentTurnPending(msgs, now)).toBe(true);
    expect(agentTurnPending(msgs, now + CHAT_TURN_LOCK_MS)).toBe(false);
  });
});

describe("inAnswerOrder", () => {
  const at = (s: string) => `2026-09-28T00:${s}Z`;
  const ids = (msgs: readonly Message[]) => msgs.map((m) => m.id);

  it("shows a message that waited after the reply it waited for", () => {
    const sorted = [
      message({ id: "u1", from_type: "user", created_at: at("01:00") }),
      message({ id: "u2", from_type: "user", created_at: at("01:10") }),
      message({ id: "u3", from_type: "user", created_at: at("01:20") }),
      message({ id: "i1", from_type: "agent", correlation_id: "u1", created_at: at("01:30"), payload: { message: "x", interim: true } }),
      message({ id: "a1", from_type: "agent", correlation_id: "u1", created_at: at("02:00") }),
      message({ id: "a2", from_type: "agent", correlation_id: "u2", created_at: at("03:00") }),
      message({ id: "a3", from_type: "agent", correlation_id: "u3", created_at: at("04:00") }),
    ];
    expect(ids(inAnswerOrder(sorted))).toEqual(["u1", "i1", "a1", "u2", "a2", "u3", "a3"]);
  });

  it("leaves turns that did not overlap alone", () => {
    const sorted = [
      message({ id: "u1", from_type: "user", created_at: at("01:00") }),
      message({ id: "a1", from_type: "agent", correlation_id: "u1", created_at: at("02:00") }),
      message({ id: "u2", from_type: "user", created_at: at("03:00") }),
      message({ id: "a2", from_type: "agent", created_at: at("04:00") }),
    ];
    expect(ids(inAnswerOrder(sorted))).toEqual(["u1", "a1", "u2", "a2"]);
  });

  it("keeps time order when a time is unreadable", () => {
    const sorted = [
      message({ id: "u1", from_type: "user", created_at: at("01:00") }),
      message({ id: "u2", from_type: "user", created_at: "" }),
      message({ id: "a1", from_type: "agent", correlation_id: "u1", created_at: at("02:00") }),
    ];
    expect(ids(inAnswerOrder(sorted))).toEqual(["u1", "u2", "a1"]);
  });
});
