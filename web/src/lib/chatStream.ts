// ADR-0031 (S-477): live agent replies on the agent page.
//
// The page opens GET /agents/{id}/chat/stream (Server-Sent Events) while it
// is visible and shows the reply of a running turn as it is written. The
// stream is only a preview: the stored reply is the record, and the chat
// poll keeps running (30 s while the stream is healthy, 10 s otherwise), so
// a missed event, a gap or a dropped stream never loses a message.
//
// Events (named, `data` is JSON; see docs/api-design.md):
//   snapshot {turn, seq, text, reasoning, step, tools}  text so far, on connect
//   delta    {turn, seq, text, reasoning}               more text
//   tool     {turn, seq, step, name, call?, state, ok?}  a tool started/finished
//   done     {turn, message_id, interim?}               a reply was stored
//   ended    {turn, reason}                             cancelled / reset / failed
//   gap      {turn}                                     this turn is not followed
//   ping     {}                                         keep-alive (15 s)
// A turn is the id of the user message the agent is answering.

import { useEffect, useState } from "react";
import { stripStatusMarker } from "./chat";

export type LiveTool = {
  readonly step: number;
  readonly name: string;
  readonly call?: string;
  readonly state: "started" | "finished";
  readonly ok?: boolean;
};

/** An S-195 interim reply already stored, shown here until the chat has it. */
export type LiveStoredPart = {
  readonly messageId: string;
  readonly text: string;
  readonly tools: readonly LiveTool[];
};

export type LiveTurnStatus = "live" | "gap" | "done";

export type LiveTurn = {
  readonly turn: string;
  readonly seq: number;
  readonly text: string;
  readonly reasoning: string;
  readonly tools: readonly LiveTool[];
  readonly stored: readonly LiveStoredPart[];
  readonly status: LiveTurnStatus;
  /** The final reply's id, once "done" arrives. */
  readonly messageId?: string;
  readonly updatedAt: number;
};

export type LiveTurns = Readonly<Record<string, LiveTurn>>;

export const CHAT_STREAM_EVENTS = ["snapshot", "delta", "tool", "done", "ended", "gap", "ping"] as const;
export type ChatStreamEventType = (typeof CHAT_STREAM_EVENTS)[number];

/** No event at all (pings come every 15 s) for this long: reconnect. */
export const CHAT_STREAM_WATCHDOG_MS = 45_000;
/** The server refused the stream (off, forbidden, busy) or the sign-in
 *  lapsed: keep polling and try again after this long. The first refusal
 *  waits only as long as the server's Retry-After for a busy answer: a
 *  closed stream holds its slot until the server's next ping fails (about
 *  15 s through the tunnel), so a few quick reloads can fill the
 *  per-agent limit for a moment. Later refusals wait 5 minutes. */
export const CHAT_STREAM_FIRST_BACKOFF_MS = 30_000;
export const CHAT_STREAM_BACKOFF_MS = 5 * 60_000;
/** A turn with no event for this long is dropped (the hub forgets turns
 *  after 2 minutes); the stored reply arrives through the poll. */
export const CHAT_STREAM_TURN_TTL_MS = 3 * 60_000;
/** The chat poll while the stream is healthy, and while it is not. */
export const CHAT_POLL_STREAMING_MS = 30_000;
export const CHAT_POLL_FALLBACK_MS = 10_000;

type Data = Record<string, unknown>;

function asData(raw: unknown): Data | null {
  return typeof raw === "object" && raw !== null && !Array.isArray(raw) ? (raw as Data) : null;
}

function str(v: unknown): string {
  return typeof v === "string" ? v : "";
}

function num(v: unknown): number {
  return typeof v === "number" && Number.isFinite(v) ? v : 0;
}

function toolOf(raw: unknown): LiveTool | null {
  const d = asData(raw);
  const name = str(d?.name);
  const state = d?.state;
  if (!d || !name || (state !== "started" && state !== "finished")) return null;
  const call = str(d.call);
  return {
    step: num(d.step),
    name,
    ...(call ? { call } : {}),
    state,
    ...(typeof d.ok === "boolean" ? { ok: d.ok } : {}),
  };
}

/** Parses an event's data; anything that is not a JSON object is null. */
export function parseChatStreamData(raw: string): Data | null {
  try {
    return asData(JSON.parse(raw));
  } catch {
    return null;
  }
}

/** Same rule as the hub: "finished" completes the newest matching
 *  "started" line; anything else is a new line. */
export function applyLiveTool(tools: readonly LiveTool[], ev: LiveTool): LiveTool[] {
  if (ev.state === "finished") {
    for (let i = tools.length - 1; i >= 0; i--) {
      const t = tools[i];
      if (t.state === "started" && t.step === ev.step && t.name === ev.name && t.call === ev.call) {
        const next = tools.slice();
        next[i] = { ...t, state: "finished", ...(ev.ok === undefined ? {} : { ok: ev.ok }) };
        return next;
      }
    }
  }
  return [...tools, ev];
}

function emptyTurn(turn: string, now: number): LiveTurn {
  return { turn, seq: 0, text: "", reasoning: "", tools: [], stored: [], status: "live", updatedAt: now };
}

function withTurn(turns: LiveTurns, t: LiveTurn): LiveTurns {
  return { ...turns, [t.turn]: t };
}

function gapped(t: LiveTurn, now: number): LiveTurn {
  return { ...t, text: "", reasoning: "", tools: [], status: "gap", updatedAt: now };
}

// A runtime event (delta, tool) must be the next seq of a followed turn. A
// turn first seen past seq 1 started before this page was listening (the
// snapshot would have carried it), so it is a gap.
function nextRuntimeTurn(turns: LiveTurns, turn: string, seq: number, now: number): LiveTurn | "skip" | "gap" {
  const t = turns[turn];
  if (!t) return seq === 1 ? emptyTurn(turn, now) : "gap";
  if (t.status !== "live" || seq <= t.seq) return "skip";
  if (seq !== t.seq + 1) return "gap";
  return t;
}

function applyRuntime(turns: LiveTurns, type: "delta" | "tool", d: Data, turn: string, now: number): LiveTurns {
  const seq = num(d.seq);
  const t = nextRuntimeTurn(turns, turn, seq, now);
  if (t === "skip") return turns;
  if (t === "gap") return withTurn(turns, gapped(turns[turn] ?? emptyTurn(turn, now), now));
  if (type === "delta") {
    return withTurn(turns, {
      ...t,
      seq,
      text: t.text + str(d.text),
      reasoning: t.reasoning + str(d.reasoning),
      updatedAt: now,
    });
  }
  const tool = toolOf(d);
  if (!tool) return withTurn(turns, { ...t, seq, updatedAt: now });
  return withTurn(turns, { ...t, seq, tools: applyLiveTool(t.tools, tool), updatedAt: now });
}

function applyDone(turns: LiveTurns, d: Data, turn: string, now: number): LiveTurns {
  const t = turns[turn];
  const messageId = str(d.message_id);
  if (!t || !messageId) return turns;
  if (d.interim === true) {
    // The text so far is now a stored reply; the turn goes on.
    const stored = t.status === "live" ? [...t.stored, { messageId, text: t.text, tools: t.tools }] : t.stored;
    return withTurn(turns, { ...t, text: "", reasoning: "", tools: [], stored, updatedAt: now });
  }
  return withTurn(turns, { ...t, status: "done", messageId, updatedAt: now });
}

/** Applies one stream event to the live turns. Unknown or malformed events
 *  leave them as they are. */
export function applyChatStreamEvent(turns: LiveTurns, type: string, data: unknown, now: number): LiveTurns {
  const d = asData(data);
  const turn = str(d?.turn);
  if (!d || !turn) return turns;
  switch (type) {
    case "snapshot": {
      const tools = Array.isArray(d.tools) ? d.tools.map(toolOf).filter((t): t is LiveTool => t !== null) : [];
      return withTurn(turns, {
        ...emptyTurn(turn, now),
        seq: num(d.seq),
        text: str(d.text),
        reasoning: str(d.reasoning),
        tools,
        stored: turns[turn]?.stored ?? [],
      });
    }
    case "delta":
    case "tool":
      return applyRuntime(turns, type, d, turn, now);
    case "done":
      return applyDone(turns, d, turn, now);
    case "gap":
      return withTurn(turns, gapped(turns[turn] ?? emptyTurn(turn, now), now));
    case "ended": {
      if (!turns[turn]) return turns;
      const rest = { ...turns };
      delete rest[turn];
      return rest;
    }
    default:
      return turns;
  }
}

/** Drops turns with no event for `ttlMs`; returns the same object when
 *  nothing was dropped. */
export function pruneLiveTurns(turns: LiveTurns, now: number, ttlMs: number = CHAT_STREAM_TURN_TTL_MS): LiveTurns {
  const stale = Object.values(turns).filter((t) => now - t.updatedAt > ttlMs);
  if (stale.length === 0) return turns;
  const rest = { ...turns };
  for (const t of stale) delete rest[t.turn];
  return rest;
}

/** What the page draws for one turn: the stored parts the chat does not
 *  have yet, then the reply being written. */
export type LiveTurnView = {
  readonly turn: string;
  readonly text: string;
  readonly reasoning: string;
  readonly tools: readonly LiveTool[];
  readonly streaming: boolean;
};

export function liveTurnViews(turns: LiveTurns, storedIds: ReadonlySet<string>): LiveTurnView[] {
  const views: LiveTurnView[] = [];
  const ordered = Object.values(turns).sort((a, b) => a.updatedAt - b.updatedAt);
  for (const t of ordered) {
    const parts = t.stored.filter((p) => !storedIds.has(p.messageId));
    const current = t.status === "live" || (t.status === "done" && !storedIds.has(t.messageId ?? ""));
    const texts = parts.map((p) => p.text);
    const tools = parts.flatMap((p) => p.tools);
    if (current) {
      texts.push(t.text);
      tools.push(...t.tools);
    }
    const text = texts.filter((s) => s.trim() !== "").join("\n\n");
    const reasoning = t.status === "live" ? t.reasoning : "";
    if (!text && !reasoning && tools.length === 0) continue;
    views.push({ turn: t.turn, text, reasoning, tools, streaming: t.status === "live" });
  }
  return views;
}

/** How much the views hold: grows as a reply streams in. */
export function liveViewsSize(views: readonly LiveTurnView[]): number {
  return views.reduce((n, v) => n + v.text.length + v.reasoning.length + v.tools.length, 0);
}

const STATUS_PREFIX = "skquad_status";

/** Text being written, ready for markdown: the runtime's status marker is
 *  dropped even while only part of it has arrived, and a mermaid fence
 *  shows as code until the stored reply draws the diagram. */
export function liveMarkdown(text: string): string {
  let out = stripStatusMarker(text);
  const cut = out.lastIndexOf("\n");
  const last = out.slice(cut + 1).replace(/^[ \t>*_-]*`?/, "").toLowerCase();
  if (last.length >= 3 && (STATUS_PREFIX.startsWith(last) || last.startsWith(STATUS_PREFIX))) {
    out = out.slice(0, Math.max(cut, 0)).trimEnd();
  }
  return out.replace(/^([ \t]*(?:```|~~~)[ \t]*)mermaid\b/gim, "$1text");
}

/** "Thought for 12 s" from a stored reply's payload.thinking_ms. */
export function thoughtForLabel(thinkingMs: unknown): string {
  if (typeof thinkingMs !== "number" || !Number.isFinite(thinkingMs) || thinkingMs <= 0) return "";
  const s = Math.max(1, Math.round(thinkingMs / 1000));
  if (s < 60) return `Thought for ${s} s`;
  const m = Math.floor(s / 60);
  const rest = s % 60;
  return rest ? `Thought for ${m} min ${rest} s` : `Thought for ${m} min`;
}

export type ChatStreamState = {
  /** Live turns of this agent. */
  readonly turns: LiveTurns;
  /** The stream is open and events (pings at least) are arriving. */
  readonly healthy: boolean;
  /** Bumped on every done/ended: the chat should be read again. */
  readonly replyTick: number;
};

type Source = Pick<EventSource, "addEventListener" | "close" | "readyState"> & {
  onopen: EventSource["onopen"];
  onerror: EventSource["onerror"];
};

/** Follows an agent's chat stream while the page is visible. `enabled` is
 *  false in token mode: EventSource cannot send the Authorization header,
 *  only the session cookie. */
export function useChatStream(agentId: string, enabled: boolean): ChatStreamState {
  const [turns, setTurns] = useState<LiveTurns>({});
  const [healthy, setHealthy] = useState(false);
  const [replyTick, setReplyTick] = useState(0);

  useEffect(() => {
    if (!enabled || !agentId || typeof EventSource === "undefined") return;
    const url = `/proxy/agents/${encodeURIComponent(agentId)}/chat/stream`;
    let source: Source | null = null;
    let watchdog: number | undefined;
    let retry: number | undefined;
    let blockedUntil = 0;
    let refusals = 0;

    const close = () => {
      window.clearTimeout(watchdog);
      source?.close();
      source = null;
      setHealthy(false);
    };
    const arm = () => {
      window.clearTimeout(watchdog);
      watchdog = window.setTimeout(() => {
        close();
        open();
      }, CHAT_STREAM_WATCHDOG_MS);
    };
    const onEvent = (type: ChatStreamEventType, raw: string) => {
      arm();
      setHealthy(true);
      if (type === "ping") return;
      const data = parseChatStreamData(raw);
      setTurns((t) => applyChatStreamEvent(t, type, data, Date.now()));
      if (type === "done" || type === "ended") setReplyTick((n) => n + 1);
    };
    function open() {
      if (source || document.visibilityState !== "visible" || Date.now() < blockedUntil) return;
      const src: Source = new EventSource(url);
      source = src;
      arm();
      src.onopen = () => {
        refusals = 0;
        arm();
        setHealthy(true);
      };
      for (const type of CHAT_STREAM_EVENTS) {
        src.addEventListener(type, (e) => onEvent(type, (e as MessageEvent<string>).data));
      }
      src.onerror = () => {
        setHealthy(false);
        // CONNECTING: the browser tries again by itself (retry: 3000).
        // CLOSED: the answer was not a stream (404 off, 403, 503 busy, a
        // sign-in page): poll, and ask again later.
        if (src.readyState !== EventSource.CLOSED || source !== src) return;
        close();
        refusals++;
        const wait = refusals === 1 ? CHAT_STREAM_FIRST_BACKOFF_MS : CHAT_STREAM_BACKOFF_MS;
        blockedUntil = Date.now() + wait;
        window.clearTimeout(retry);
        retry = window.setTimeout(open, wait);
      };
    }
    const onVisibility = () => {
      if (document.visibilityState === "visible") open();
      else close();
    };
    const pruner = window.setInterval(() => setTurns((t) => pruneLiveTurns(t, Date.now())), 30_000);

    open();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      document.removeEventListener("visibilitychange", onVisibility);
      window.clearInterval(pruner);
      window.clearTimeout(retry);
      close();
      setTurns({});
    };
  }, [agentId, enabled]);

  return { turns, healthy, replyTick };
}
