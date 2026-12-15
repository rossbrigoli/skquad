// ADR-0031 (S-477): useChatStream against a fake EventSource: events reach
// the live turns, the watchdog reconnects a silent stream, a refused stream
// backs off, and a hidden page closes its stream.
import { act, renderHook } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  CHAT_STREAM_BACKOFF_MS,
  CHAT_STREAM_FIRST_BACKOFF_MS,
  CHAT_STREAM_TURN_TTL_MS,
  CHAT_STREAM_WATCHDOG_MS,
  useChatStream,
} from "./chatStream";

class FakeEventSource {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSED = 2;
  static instances: FakeEventSource[] = [];
  readonly url: string;
  readyState = FakeEventSource.CONNECTING;
  onopen: ((e: Event) => void) | null = null;
  onerror: ((e: Event) => void) | null = null;
  closed = false;
  private readonly listeners = new Map<string, ((e: MessageEvent<string>) => void)[]>();

  constructor(url: string) {
    this.url = url;
    FakeEventSource.instances.push(this);
  }

  addEventListener(type: string, fn: (e: MessageEvent<string>) => void) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn]);
  }

  close() {
    this.closed = true;
    this.readyState = FakeEventSource.CLOSED;
  }

  open() {
    this.readyState = FakeEventSource.OPEN;
    this.onopen?.(new Event("open"));
  }

  emit(type: string, data: unknown) {
    const raw = typeof data === "string" ? data : JSON.stringify(data);
    for (const fn of this.listeners.get(type) ?? []) fn(new MessageEvent(type, { data: raw }));
  }

  fail(state: number) {
    this.readyState = state;
    this.onerror?.(new Event("error"));
  }
}

let visibility: DocumentVisibilityState = "visible";

function setVisibility(state: DocumentVisibilityState) {
  visibility = state;
  document.dispatchEvent(new Event("visibilitychange"));
}

function latest(): FakeEventSource {
  return FakeEventSource.instances[FakeEventSource.instances.length - 1];
}

beforeEach(() => {
  vi.useFakeTimers();
  FakeEventSource.instances = [];
  visibility = "visible";
  vi.stubGlobal("EventSource", FakeEventSource);
  vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("useChatStream", () => {
  it("does nothing when off, without an agent, or without EventSource", () => {
    renderHook(() => useChatStream("a1", false));
    renderHook(() => useChatStream("", true));
    vi.stubGlobal("EventSource", undefined);
    renderHook(() => useChatStream("a1", true));
    expect(FakeEventSource.instances).toHaveLength(0);
  });

  it("follows events into live turns and counts replies", () => {
    const { result } = renderHook(() => useChatStream("agent 1", true));
    const src = latest();
    expect(src.url).toBe("/proxy/agents/agent%201/chat/stream");
    expect(result.current.healthy).toBe(false);

    act(() => src.open());
    expect(result.current.healthy).toBe(true);

    act(() => {
      src.emit("delta", { turn: "t1", seq: 1, text: "Hi" });
      src.emit("ping", {});
      src.emit("delta", "not json");
    });
    expect(result.current.turns.t1.text).toBe("Hi");
    expect(result.current.replyTick).toBe(0);

    act(() => src.emit("done", { turn: "t1", message_id: "m1" }));
    expect(result.current.turns.t1.status).toBe("done");
    expect(result.current.replyTick).toBe(1);
    act(() => src.emit("ended", { turn: "t1", reason: "reset" }));
    expect(result.current.turns).toEqual({});
    expect(result.current.replyTick).toBe(2);
  });

  it("reconnects a stream that goes quiet", () => {
    renderHook(() => useChatStream("a1", true));
    const first = latest();
    act(() => first.open());
    act(() => vi.advanceTimersByTime(CHAT_STREAM_WATCHDOG_MS - 1000));
    act(() => first.emit("ping", {})); // a ping re-arms the watchdog
    act(() => vi.advanceTimersByTime(CHAT_STREAM_WATCHDOG_MS - 1000));
    expect(FakeEventSource.instances).toHaveLength(1);
    act(() => vi.advanceTimersByTime(2000));
    expect(first.closed).toBe(true);
    expect(FakeEventSource.instances).toHaveLength(2);
  });

  it("lets the browser retry a dropped stream, and backs off from a refused one", () => {
    const { result } = renderHook(() => useChatStream("a1", true));
    const first = latest();
    act(() => first.open());
    act(() => first.fail(FakeEventSource.CONNECTING));
    expect(result.current.healthy).toBe(false);
    expect(first.closed).toBe(false);

    act(() => first.fail(FakeEventSource.CLOSED));
    expect(first.closed).toBe(true);
    // Not again while backing off, even when the page comes back.
    act(() => setVisibility("hidden"));
    act(() => setVisibility("visible"));
    expect(FakeEventSource.instances).toHaveLength(1);
    // The first refusal waits 30 s (a stale stream may hold the slot).
    act(() => vi.advanceTimersByTime(CHAT_STREAM_FIRST_BACKOFF_MS));
    expect(FakeEventSource.instances).toHaveLength(2);

    // A second refusal in a row waits 5 minutes.
    act(() => latest().fail(FakeEventSource.CLOSED));
    act(() => vi.advanceTimersByTime(CHAT_STREAM_FIRST_BACKOFF_MS));
    expect(FakeEventSource.instances).toHaveLength(2);
    act(() => vi.advanceTimersByTime(CHAT_STREAM_BACKOFF_MS - CHAT_STREAM_FIRST_BACKOFF_MS));
    expect(FakeEventSource.instances).toHaveLength(3);

    // An open stream starts the count again.
    act(() => latest().open());
    act(() => latest().fail(FakeEventSource.CLOSED));
    act(() => vi.advanceTimersByTime(CHAT_STREAM_FIRST_BACKOFF_MS));
    expect(FakeEventSource.instances).toHaveLength(4);
  });

  it("ignores an error from a stream it already replaced", () => {
    renderHook(() => useChatStream("a1", true));
    const first = latest();
    act(() => vi.advanceTimersByTime(CHAT_STREAM_WATCHDOG_MS));
    const second = latest();
    expect(second).not.toBe(first);
    act(() => first.fail(FakeEventSource.CLOSED));
    expect(second.closed).toBe(false);
  });

  it("closes while the page is hidden and opens again when visible", () => {
    const { result } = renderHook(() => useChatStream("a1", true));
    act(() => latest().open());
    act(() => setVisibility("hidden"));
    expect(latest().closed).toBe(true);
    expect(result.current.healthy).toBe(false);
    act(() => setVisibility("visible"));
    expect(FakeEventSource.instances).toHaveLength(2);
    expect(latest().closed).toBe(false);
  });

  it("does not open while hidden", () => {
    visibility = "hidden";
    renderHook(() => useChatStream("a1", true));
    expect(FakeEventSource.instances).toHaveLength(0);
  });

  it("drops idle turns and cleans up on unmount", () => {
    const { result, unmount } = renderHook(() => useChatStream("a1", true));
    const src = latest();
    act(() => src.emit("delta", { turn: "t1", seq: 1, text: "Hi" }));
    act(() => {
      // Keep the stream alive past the turn's TTL.
      for (let t = 0; t < CHAT_STREAM_TURN_TTL_MS + 60_000; t += 15_000) {
        vi.advanceTimersByTime(15_000);
        src.emit("ping", {});
      }
    });
    expect(result.current.turns).toEqual({});
    unmount();
    expect(src.closed).toBe(true);
  });
});
