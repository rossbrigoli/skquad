// S-426: Diagnostics cause grouping, summary figures, time windows and
// the search match.
import { describe, expect, it } from "vitest";
import {
  deadLetterCause,
  diedAt,
  matchesDeadLetterText,
  summarizeDeadLetters,
  windowSince,
} from "./diagnostics";
import type { InboxMessageRow } from "./inbox";

function msg(over: Partial<InboxMessageRow> = {}): InboxMessageRow {
  return {
    id: "m1",
    from_type: "agent",
    from_id: "a0",
    to_agent_id: "a1",
    squad_id: "s1",
    type: "consult",
    status: "dead",
    attempts: 3,
    max_attempts: 3,
    created_at: "2026-12-10T00:00:00Z",
    ...over,
  };
}

const cause = (reason: string) => deadLetterCause(msg({ terminal_reason: reason })).key;

describe("deadLetterCause", () => {
  it("reads provider error dumps as causes a person can act on", () => {
    expect(
      cause(
        'LLM call failed: litellm.RateLimitError: RateLimitError: OpenAIException - { "error": { "message": "You have no credits remaining.',
      ),
    ).toBe("credits");
    expect(cause("LLM call failed: litellm.AuthenticationError: Incorrect API key provided: sk-...")).toBe("auth");
    expect(
      cause(
        'LLM call failed: litellm.BadRequestError: OpenAIException - litellm.NotFoundError: AnthropicException - {"type":"not_found_error"}',
      ),
    ).toBe("model-missing");
    expect(cause("LLM call failed: litellm.BadRequestError: Invalid 'tools[1].name': string does not match pattern")).toBe(
      "bad-request",
    );
    expect(cause("LLM returned an empty reply")).toBe("empty-reply");
    expect(cause("message expired before delivery")).toBe("expired");
    expect(cause("something new")).toBe("other");
    expect(cause("")).toBe("other");
  });

  it("puts credit exhaustion ahead of the bad-request wrapper around it", () => {
    expect(cause('BadRequestError: {"type":"insufficient_quota","code":"credit_balance_exhausted"}')).toBe("credits");
  });

  it("knows consult timeouts by reason or payload flag", () => {
    expect(cause("consult_timeout")).toBe("consult-timeout");
    expect(deadLetterCause(msg({ payload: { consult_timeout: true } })).key).toBe("consult-timeout");
  });

  it("does not read 'ttl' inside other words as an expiry", () => {
    expect(cause("the settlement failed")).toBe("other");
  });
});

describe("summarizeDeadLetters", () => {
  it("counts messages, the last day, recipients and causes, most first", () => {
    const now = new Date("2026-12-14T12:00:00Z");
    const s = summarizeDeadLetters(
      [
        msg({ id: "1", to_agent_id: "a1", delivered_at: "2026-12-14T01:00:00Z", terminal_reason: "empty reply" }),
        msg({ id: "2", to_agent_id: "a1", delivered_at: "2026-12-12T01:00:00Z", terminal_reason: "empty reply" }),
        msg({ id: "3", to_agent_id: "a2", terminal_reason: "RateLimitError" }),
      ],
      now,
    );
    expect(s.total).toBe(3);
    expect(s.lastDay).toBe(1);
    expect(s.agents).toBe(2);
    expect(s.causes.map((c) => [c.key, c.count])).toEqual([
      ["empty-reply", 2],
      ["credits", 1],
    ]);
  });
});

describe("helpers", () => {
  it("diedAt prefers the dead time over the creation time", () => {
    expect(diedAt(msg({ delivered_at: "2026-12-11T00:00:00Z" }))).toBe("2026-12-11T00:00:00Z");
    expect(diedAt(msg())).toBe("2026-12-10T00:00:00Z");
  });

  it("windowSince gives an RFC3339 bound rounded to the minute", () => {
    const now = new Date("2026-12-14T12:34:56.789Z");
    expect(windowSince("", now)).toBe("");
    expect(windowSince("24h", now)).toBe("2026-12-13T12:34:00Z");
    expect(windowSince("7d", now)).toBe("2026-12-07T12:34:00Z");
    expect(windowSince("30d", now)).toBe("2026-11-14T12:34:00Z");
  });

  it("search matches the cause, the raw reason and the type", () => {
    const m = msg({ terminal_reason: "LLM returned an empty reply", type: "delegate" });
    expect(matchesDeadLetterText(m, "")).toBe(true);
    expect(matchesDeadLetterText(m, "Empty REPLY")).toBe(true);
    expect(matchesDeadLetterText(m, "delegate")).toBe(true);
    expect(matchesDeadLetterText(m, "model returned")).toBe(true);
    expect(matchesDeadLetterText(m, "credits")).toBe(false);
  });
});
