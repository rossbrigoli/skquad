// ADR-0031 (S-477): the chat stream reducer and its view helpers.
import { describe, expect, it } from "vitest";
import {
  applyChatStreamEvent,
  applyLiveTool,
  liveMarkdown,
  liveTurnViews,
  liveViewsSize,
  parseChatStreamData,
  pruneLiveTurns,
  thoughtForLabel,
  type LiveTurns,
} from "./chatStream";

const T = "turn-1";

function run(events: [string, unknown][], start: LiveTurns = {}, now = 1000): LiveTurns {
  return events.reduce((turns, [type, data]) => applyChatStreamEvent(turns, type, data, now), start);
}

describe("parseChatStreamData", () => {
  it("parses a JSON object and nothing else", () => {
    expect(parseChatStreamData('{"turn":"a"}')).toEqual({ turn: "a" });
    expect(parseChatStreamData("[1]")).toBeNull();
    expect(parseChatStreamData("null")).toBeNull();
    expect(parseChatStreamData("not json")).toBeNull();
  });
});

describe("applyChatStreamEvent", () => {
  it("builds a turn from deltas and tools", () => {
    const turns = run([
      ["delta", { turn: T, seq: 1, text: "Hel", reasoning: "plan" }],
      ["tool", { turn: T, seq: 2, step: 1, name: "web_search", call: "c1", state: "started" }],
      ["tool", { turn: T, seq: 3, step: 1, name: "web_search", call: "c1", state: "finished", ok: true }],
      ["delta", { turn: T, seq: 4, text: "lo" }],
    ]);
    expect(turns[T]).toMatchObject({
      seq: 4,
      text: "Hello",
      reasoning: "plan",
      status: "live",
      tools: [{ step: 1, name: "web_search", call: "c1", state: "finished", ok: true }],
    });
  });

  it("ignores duplicates and turns a missed event into a gap", () => {
    let turns = run([
      ["delta", { turn: T, seq: 1, text: "a" }],
      ["delta", { turn: T, seq: 1, text: "a" }],
    ]);
    expect(turns[T].text).toBe("a");
    turns = run([["delta", { turn: T, seq: 3, text: "c" }]], turns);
    expect(turns[T]).toMatchObject({ status: "gap", text: "" });
    // Following has stopped.
    const after = run([["delta", { turn: T, seq: 4, text: "d" }]], turns);
    expect(after).toBe(turns);
  });

  it("treats a turn first seen past seq 1 as a gap", () => {
    expect(run([["delta", { turn: T, seq: 5, text: "x" }]])[T].status).toBe("gap");
    expect(run([["tool", { turn: T, seq: 2, step: 0, name: "x", state: "started" }]])[T].status).toBe("gap");
  });

  it("keeps the seq but no line for a malformed tool event", () => {
    const turns = run([
      ["delta", { turn: T, seq: 1, text: "a" }],
      ["tool", { turn: T, seq: 2, step: 1, name: "x", state: "weird" }],
    ]);
    expect(turns[T]).toMatchObject({ seq: 2, tools: [] });
  });

  it("starts from a snapshot and keeps stored parts", () => {
    let turns = run([
      ["delta", { turn: T, seq: 1, text: "first" }],
      ["done", { turn: T, message_id: "m1", interim: true }],
    ]);
    turns = run(
      [
        [
          "snapshot",
          {
            turn: T,
            seq: 6,
            text: "so far",
            reasoning: "r",
            step: 2,
            tools: [{ step: 2, name: "exec", state: "started" }, { bad: true }],
          },
        ],
      ],
      turns,
    );
    expect(turns[T]).toMatchObject({
      seq: 6,
      text: "so far",
      reasoning: "r",
      tools: [{ step: 2, name: "exec", state: "started" }],
      stored: [{ messageId: "m1", text: "first" }],
    });
    // A snapshot with no tools field is fine.
    expect(run([["snapshot", { turn: "t2", seq: 1, text: "x" }]])["t2"].tools).toEqual([]);
  });

  it("moves the text to a stored part on an interim done, and finishes on a final done", () => {
    let turns = run([
      ["delta", { turn: T, seq: 1, text: "progress", reasoning: "r" }],
      ["tool", { turn: T, seq: 2, step: 1, name: "exec", state: "started" }],
      ["done", { turn: T, message_id: "m1", interim: true }],
    ]);
    expect(turns[T]).toMatchObject({ text: "", reasoning: "", tools: [], status: "live" });
    expect(turns[T].stored).toEqual([
      { messageId: "m1", text: "progress", tools: [{ step: 1, name: "exec", state: "started" }] },
    ]);
    turns = run(
      [
        ["delta", { turn: T, seq: 3, text: "final" }],
        ["done", { turn: T, message_id: "m2" }],
      ],
      turns,
    );
    expect(turns[T]).toMatchObject({ status: "done", messageId: "m2", text: "final" });
    // Events after done are ignored.
    expect(run([["delta", { turn: T, seq: 4, text: "late" }]], turns)).toBe(turns);
  });

  it("stores nothing from a gapped turn on an interim done", () => {
    const turns = run([
      ["gap", { turn: T }],
      ["done", { turn: T, message_id: "m1", interim: true }],
    ]);
    expect(turns[T]).toMatchObject({ status: "gap", stored: [] });
  });

  it("ignores done without a known turn or message id", () => {
    const start = run([["delta", { turn: T, seq: 1, text: "a" }]]);
    expect(run([["done", { turn: "other", message_id: "m" }]], start)).toBe(start);
    expect(run([["done", { turn: T }]], start)).toBe(start);
  });

  it("forgets a turn when it ends", () => {
    const start = run([["delta", { turn: T, seq: 1, text: "a" }]]);
    expect(run([["ended", { turn: T, reason: "cancelled" }]], start)).toEqual({});
    expect(run([["ended", { turn: "other", reason: "reset" }]], start)).toBe(start);
  });

  it("marks a gap even for a turn not seen yet", () => {
    expect(run([["gap", { turn: T }]])[T]).toMatchObject({ status: "gap", text: "" });
  });

  it("ignores malformed and unknown events", () => {
    const start = run([["delta", { turn: T, seq: 1, text: "a" }]]);
    expect(applyChatStreamEvent(start, "delta", null, 1)).toBe(start);
    expect(applyChatStreamEvent(start, "delta", { seq: 2, text: "b" }, 1)).toBe(start);
    expect(applyChatStreamEvent(start, "mystery", { turn: T }, 1)).toBe(start);
    // Non-string, non-number fields read as empty.
    const turns = applyChatStreamEvent(start, "delta", { turn: T, seq: 2, text: 5, reasoning: null }, 1);
    expect(turns[T].text).toBe("a");
    expect(applyChatStreamEvent({}, "delta", { turn: T, seq: "1" }, 1)[T].status).toBe("gap");
  });
});

describe("applyLiveTool", () => {
  it("finishes the newest matching started line", () => {
    const started = { step: 1, name: "exec", state: "started" as const };
    const tools = applyLiveTool([started, started], { ...started, state: "finished", ok: false });
    expect(tools).toEqual([started, { ...started, state: "finished", ok: false }]);
  });

  it("adds a line for an unmatched finish, and keeps ok unset when absent", () => {
    const tools = applyLiveTool([{ step: 1, name: "a", state: "started" }], { step: 2, name: "a", state: "finished" });
    expect(tools).toHaveLength(2);
    const done = applyLiveTool([{ step: 1, name: "a", state: "started" }], { step: 1, name: "a", state: "finished" });
    expect(done).toEqual([{ step: 1, name: "a", state: "finished" }]);
  });
});

describe("pruneLiveTurns", () => {
  it("drops idle turns and keeps the object when nothing changes", () => {
    const turns = {
      ...run([["delta", { turn: "old", seq: 1, text: "a" }]], {}, 0),
      ...run([["delta", { turn: "new", seq: 1, text: "b" }]], {}, 100_000),
    };
    const pruned = pruneLiveTurns(turns, 200_000, 150_000);
    expect(Object.keys(pruned)).toEqual(["new"]);
    expect(pruneLiveTurns(pruned, 200_000, 150_000)).toBe(pruned);
    expect(pruneLiveTurns(turns, 10)).toBe(turns);
  });
});

describe("liveTurnViews", () => {
  it("shows live text, then the finished reply until the chat has it", () => {
    let turns = run([["delta", { turn: T, seq: 1, text: "Hi", reasoning: "r" }]]);
    expect(liveTurnViews(turns, new Set())).toEqual([
      { turn: T, text: "Hi", reasoning: "r", tools: [], streaming: true },
    ]);
    turns = run([["done", { turn: T, message_id: "m1" }]], turns);
    expect(liveTurnViews(turns, new Set())).toEqual([
      { turn: T, text: "Hi", reasoning: "", tools: [], streaming: false },
    ]);
    expect(liveTurnViews(turns, new Set(["m1"]))).toEqual([]);
  });

  it("joins stored parts the chat does not have yet", () => {
    const turns = run([
      ["delta", { turn: T, seq: 1, text: "one" }],
      ["tool", { turn: T, seq: 2, step: 1, name: "exec", state: "started" }],
      ["done", { turn: T, message_id: "m1", interim: true }],
      ["delta", { turn: T, seq: 3, text: "two" }],
    ]);
    const [view] = liveTurnViews(turns, new Set());
    expect(view.text).toBe("one\n\ntwo");
    expect(view.tools).toHaveLength(1);
    expect(liveTurnViews(turns, new Set(["m1"]))[0].text).toBe("two");
  });

  it("skips turns with nothing to show and orders by last event", () => {
    const turns = {
      ...run([["gap", { turn: "gapped" }]], {}, 1),
      ...run([["delta", { turn: "b", seq: 1, text: "B" }]], {}, 3),
      ...run([["delta", { turn: "a", seq: 1, text: "A" }]], {}, 2),
    };
    expect(liveTurnViews(turns, new Set()).map((v) => v.turn)).toEqual(["a", "b"]);
  });
});

describe("liveViewsSize", () => {
  it("sums text, reasoning and tool lines", () => {
    expect(liveViewsSize([])).toBe(0);
    expect(
      liveViewsSize([
        { turn: T, text: "abc", reasoning: "de", tools: [{ step: 0, name: "x", state: "started" }], streaming: true },
      ]),
    ).toBe(6);
  });
});

describe("liveMarkdown", () => {
  it("drops a whole or partial status marker line", () => {
    expect(liveMarkdown("Done.\n\nskquad_status: done")).toBe("Done.");
    expect(liveMarkdown("Done.\n`skquad_sta")).toBe("Done.");
    expect(liveMarkdown("skq")).toBe("");
    expect(liveMarkdown("Done.\nsk")).toBe("Done.\nsk");
    expect(liveMarkdown("Done.\nskip this")).toBe("Done.\nskip this");
  });

  it("shows a mermaid fence as code while it streams", () => {
    expect(liveMarkdown("```mermaid\ngraph TD")).toBe("```text\ngraph TD");
    expect(liveMarkdown("  ~~~ Mermaid\nx")).toBe("  ~~~ text\nx");
    expect(liveMarkdown("```mermaidish")).toBe("```mermaidish");
  });
});

describe("thoughtForLabel", () => {
  it("formats seconds and minutes", () => {
    expect(thoughtForLabel(undefined)).toBe("");
    expect(thoughtForLabel("12")).toBe("");
    expect(thoughtForLabel(0)).toBe("");
    expect(thoughtForLabel(Number.NaN)).toBe("");
    expect(thoughtForLabel(300)).toBe("Thought for 1 s");
    expect(thoughtForLabel(12_400)).toBe("Thought for 12 s");
    expect(thoughtForLabel(120_000)).toBe("Thought for 2 min");
    expect(thoughtForLabel(125_000)).toBe("Thought for 2 min 5 s");
  });
});
