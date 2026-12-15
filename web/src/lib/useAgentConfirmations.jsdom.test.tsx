// ADR-0028 D5: the chat's approval requests are polled with the last
// ETag, faster while one is waiting, and a 404 (older control plane)
// stops the polling.
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("./grantsApi", () => ({
  listAgentConfirmations: vi.fn(),
}));

import { ApiError } from "./api";
import { listAgentConfirmations } from "./grantsApi";
import {
  CONFIRMATIONS_POLL_IDLE_MS,
  CONFIRMATIONS_POLL_PENDING_MS,
  useAgentConfirmations,
} from "./useAgentConfirmations";

const mocked = vi.mocked(listAgentConfirmations);

function row(state: string) {
  return {
    id: "c1",
    resource_id: "r1",
    agent_id: "a1",
    tool: "exec#make",
    state,
    can_decide: true,
    created_at: "2026-12-16T10:00:00Z",
  };
}

function page(state: string, etag: string) {
  return { data: { agent_id: "a1", confirmations: [row(state)] }, etag } as Awaited<
    ReturnType<typeof listAgentConfirmations>
  >;
}

beforeEach(() => {
  mocked.mockReset();
});

afterEach(() => {
  vi.useRealTimers();
});

describe("useAgentConfirmations", () => {
  it("loads, then sends the ETag back and keeps the list on a 304", async () => {
    mocked.mockResolvedValueOnce(page("pending", '"v1"')).mockResolvedValue({ data: null, etag: '"v1"' });
    const { result } = renderHook(() => useAgentConfirmations("a1", "tok"));
    await waitFor(() => expect(result.current.confirmations).toHaveLength(1));
    expect(mocked).toHaveBeenNthCalledWith(1, "tok", "a1", null);

    act(() => result.current.refresh());
    await waitFor(() => expect(mocked).toHaveBeenCalledTimes(2));
    expect(mocked).toHaveBeenNthCalledWith(2, "tok", "a1", '"v1"');
    expect(result.current.confirmations[0].state).toBe("pending");
  });

  it("polls every 3 s while one is waiting and every 10 s otherwise", async () => {
    vi.useFakeTimers();
    mocked.mockResolvedValueOnce(page("pending", '"v1"')).mockResolvedValue(page("denied", '"v2"'));
    const { result } = renderHook(() => useAgentConfirmations("a1", "tok"));
    await act(async () => {
      await Promise.resolve();
    });
    expect(result.current.confirmations[0].state).toBe("pending");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(CONFIRMATIONS_POLL_PENDING_MS);
    });
    expect(mocked).toHaveBeenCalledTimes(2);
    expect(result.current.confirmations[0].state).toBe("denied");

    await act(async () => {
      await vi.advanceTimersByTimeAsync(CONFIRMATIONS_POLL_PENDING_MS);
    });
    expect(mocked).toHaveBeenCalledTimes(2);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(CONFIRMATIONS_POLL_IDLE_MS - CONFIRMATIONS_POLL_PENDING_MS);
    });
    expect(mocked).toHaveBeenCalledTimes(3);
  });

  it("stops asking after a 404 and keeps the last list on other failures", async () => {
    mocked.mockRejectedValue(new ApiError(404, "not found"));
    const first = renderHook(() => useAgentConfirmations("a1", "tok"));
    await waitFor(() => expect(mocked).toHaveBeenCalledTimes(1));
    act(() => first.result.current.refresh());
    await act(async () => {
      await Promise.resolve();
    });
    expect(mocked).toHaveBeenCalledTimes(1);
    expect(first.result.current.confirmations).toEqual([]);
    first.unmount();

    mocked.mockReset();
    mocked.mockResolvedValueOnce(page("pending", '"v1"')).mockRejectedValue(new Error("network"));
    const second = renderHook(() => useAgentConfirmations("a1", "tok"));
    await waitFor(() => expect(second.result.current.confirmations).toHaveLength(1));
    act(() => second.result.current.refresh());
    await waitFor(() => expect(mocked).toHaveBeenCalledTimes(2));
    expect(second.result.current.confirmations).toHaveLength(1);
  });

  it("falls back to the body's etag when the header is missing", async () => {
    mocked
      .mockResolvedValueOnce({ data: { ...page("pending", "").data!, etag: "abc" }, etag: null })
      .mockResolvedValue({ data: null, etag: '"abc"' });
    const { result } = renderHook(() => useAgentConfirmations("a1", "tok"));
    await waitFor(() => expect(result.current.confirmations).toHaveLength(1));
    act(() => result.current.refresh());
    await waitFor(() => expect(mocked).toHaveBeenCalledTimes(2));
    expect(mocked).toHaveBeenNthCalledWith(2, "tok", "a1", '"abc"');
  });

  it("asks for nothing without an agent", async () => {
    renderHook(() => useAgentConfirmations("", "tok"));
    await act(async () => {
      await Promise.resolve();
    });
    expect(mocked).not.toHaveBeenCalled();
  });
});
