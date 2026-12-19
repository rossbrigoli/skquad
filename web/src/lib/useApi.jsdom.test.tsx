// S-189: jsdom behaviour tests for useApi (previously excluded from
// coverage as "needs a DOM env"). Covers: empty-path skip, waiting for the
// session (token + oidc modes), the S-427 cache, success, error mapping, visibility-gated
// polling, and refresh().
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const auth = vi.hoisted(() => ({
  token: "tok",
  mode: "token" as "token" | "oidc",
  user: null as { id: string } | null,
}));

vi.mock("./auth", () => ({
  useAuth: () => auth,
}));

vi.mock("./api", () => ({
  apiGet: vi.fn(),
}));

import { apiGet } from "./api";
import { useApi } from "./useApi";

const mockedGet = vi.mocked(apiGet);

beforeEach(() => {
  auth.token = "tok";
  auth.mode = "token";
  auth.user = null;
  mockedGet.mockReset();
});

afterEach(() => {
  vi.useRealTimers();
});

describe("useApi", () => {
  it("skips fetching for an empty path without an error", async () => {
    const { result } = renderHook(() => useApi(""));
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBe("");
    expect(result.current.data).toBeNull();
    expect(mockedGet).not.toHaveBeenCalled();
  });

  it("waits quietly while signed out, then fetches once the session lands (S-427)", async () => {
    auth.token = "";
    mockedGet.mockResolvedValue({ ok: true });
    const { result, rerender } = renderHook(() => useApi<{ ok: boolean }>("/x"));
    await new Promise((r) => setTimeout(r, 10));
    // Loading, never an error banner, before the session is known.
    expect(result.current).toMatchObject({ loading: true, error: "", data: null });
    expect(mockedGet).not.toHaveBeenCalled();

    auth.token = "tok";
    rerender();
    await waitFor(() => expect(result.current.data).toEqual({ ok: true }));
    expect(result.current.error).toBe("");
  });

  it("treats OIDC mode as authed via user, fetching with an empty bearer", async () => {
    auth.mode = "oidc";
    auth.token = "";
    auth.user = { id: "u1" };
    mockedGet.mockResolvedValue({ ok: true });
    const { result } = renderHook(() => useApi<{ ok: boolean }>("/me"));
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.data).toEqual({ ok: true });
    expect(mockedGet).toHaveBeenCalledWith("/me", "");
  });

  it("maps thrown Errors into the error state", async () => {
    mockedGet.mockRejectedValue(new Error("boom 500"));
    const { result } = renderHook(() => useApi("/x"));
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBe("boom 500");
    expect(result.current.data).toBeNull();
  });

  it("maps non-Error throws to 'request failed'", async () => {
    mockedGet.mockRejectedValue("string failure");
    const { result } = renderHook(() => useApi("/x"));
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBe("request failed");
  });

  it("refresh() re-runs the fetch", async () => {
    mockedGet.mockResolvedValue(1).mockResolvedValueOnce(0);
    const { result } = renderHook(() => useApi<number>("/n"));
    await waitFor(() => expect(result.current.data).toBe(0));
    act(() => result.current.refresh());
    await waitFor(() => expect(result.current.data).toBe(1));
    expect(mockedGet).toHaveBeenCalledTimes(2);
  });

  it("refreshAsync waits for fresh data and reports failures through the normal error state", async () => {
    mockedGet.mockResolvedValueOnce("initial").mockResolvedValueOnce("updated").mockRejectedValueOnce(new Error("offline"));
    const { result } = renderHook(() => useApi<string>("/manual-check"));
    await waitFor(() => expect(result.current.data).toBe("initial"));
    await act(async () => result.current.refreshAsync());
    expect(result.current.data).toBe("updated");
    await act(async () => result.current.refreshAsync());
    expect(result.current.error).toBe("offline");
    expect(result.current.data).toBeNull();
  });

  it("polls on an interval only while the document is visible", async () => {
    vi.useFakeTimers();
    mockedGet.mockResolvedValue("v");
    renderHook(() => useApi<string>("/poll", 1000));
    await act(async () => {
      vi.advanceTimersByTime(0);
    });
    expect(mockedGet).toHaveBeenCalledTimes(1);

    await act(async () => {
      vi.advanceTimersByTime(1000);
    });
    expect(mockedGet).toHaveBeenCalledTimes(2);

    // Hidden tab: the interval fires but load() is skipped.
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden");
    await act(async () => {
      vi.advanceTimersByTime(3000);
    });
    expect(mockedGet).toHaveBeenCalledTimes(2);
  });

  it("clears its timer on unmount", async () => {
    vi.useFakeTimers();
    mockedGet.mockResolvedValue("v");
    const { unmount } = renderHook(() => useApi<string>("/poll", 1000));
    await act(async () => {
      vi.advanceTimersByTime(0);
    });
    const before = mockedGet.mock.calls.length;
    unmount();
    await act(async () => {
      vi.advanceTimersByTime(5000);
    });
    expect(mockedGet).toHaveBeenCalledTimes(before);
  });

  it("reports the HTTP status of a failed fetch, 0 when there is none", async () => {
    mockedGet.mockRejectedValueOnce(Object.assign(new Error("Not Found"), { status: 404 }));
    const { result } = renderHook(() => useApi("/x"));
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.errorStatus).toBe(404);

    mockedGet.mockRejectedValueOnce(new Error("network down"));
    act(() => result.current.refresh());
    await waitFor(() => expect(result.current.error).toBe("network down"));
    expect(result.current.errorStatus).toBe(0);
  });

  it("keeps the previous path's data on a path change by default", async () => {
    let release: (v: string) => void = () => {};
    mockedGet.mockResolvedValueOnce("a").mockImplementationOnce(() => new Promise((r) => (release = r)));
    const { result, rerender } = renderHook(({ p }) => useApi<string>(p), { initialProps: { p: "/a" } });
    await waitFor(() => expect(result.current.data).toBe("a"));
    rerender({ p: "/b" });
    expect(result.current).toMatchObject({ data: "a", loading: false });
    await act(async () => release("b"));
    expect(result.current.data).toBe("b");
  });

  it("with resetOnPathChange, reports loading and no data until the new path's data lands", async () => {
    let release: (v: string) => void = () => {};
    mockedGet.mockResolvedValueOnce("a").mockImplementationOnce(() => new Promise((r) => (release = r)));
    const { result, rerender } = renderHook(({ p }) => useApi<string>(p, 0, { resetOnPathChange: true }), {
      initialProps: { p: "/a" },
    });
    await waitFor(() => expect(result.current.data).toBe("a"));
    rerender({ p: "/b" });
    expect(result.current).toMatchObject({ data: null, loading: true, error: "" });
    await act(async () => release("b"));
    expect(result.current).toMatchObject({ data: "b", loading: false });
  });

  it("with resetOnPathChange, a switch to the empty path settles at once", async () => {
    mockedGet.mockResolvedValueOnce("a");
    const { result, rerender } = renderHook(({ p }) => useApi<string>(p, 0, { resetOnPathChange: true }), {
      initialProps: { p: "/a" },
    });
    await waitFor(() => expect(result.current.data).toBe("a"));
    rerender({ p: "" });
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.data).toBeNull();
  });

  describe("cache (S-427)", () => {
    it("refreshes a persistent header on navigation without clearing the current value", async () => {
      mockedGet.mockResolvedValueOnce("original").mockResolvedValueOnce("edited");
      const { result, rerender } = renderHook(
        (route: string) => useApi<string>("/squads", 0, { revalidateKey: route }),
        { initialProps: "/squads/one/settings" },
      );
      await waitFor(() => expect(result.current.data).toBe("original"));
      rerender("/squads/one/settings");
      expect(mockedGet).toHaveBeenCalledTimes(1);
      rerender("/squads/one/board");
      expect(result.current).toMatchObject({ data: "original", loading: false });
      await waitFor(() => expect(result.current.data).toBe("edited"));
    });

    it("shows a path's last answer at once on the next mount, then refreshes it", async () => {
      mockedGet.mockResolvedValueOnce("first");
      const first = renderHook(() => useApi<string>("/cached"));
      await waitFor(() => expect(first.result.current.data).toBe("first"));
      first.unmount();

      let release: (v: string) => void = () => {};
      mockedGet.mockImplementationOnce(() => new Promise((r) => (release = r)));
      const second = renderHook(() => useApi<string>("/cached"));
      // First render, before any effect: the cached answer, not a spinner.
      expect(second.result.current).toMatchObject({ data: "first", loading: false, error: "" });
      await act(async () => release("second"));
      expect(second.result.current.data).toBe("second");
      expect(mockedGet).toHaveBeenCalledTimes(2);
    });

    it("shares one request between two readers of a path", async () => {
      let release: (v: string) => void = () => {};
      mockedGet.mockImplementationOnce(() => new Promise((r) => (release = r)));
      const a = renderHook(() => useApi<string>("/shared"));
      const b = renderHook(() => useApi<string>("/shared"));
      await act(async () => release("one"));
      expect(a.result.current.data).toBe("one");
      expect(b.result.current.data).toBe("one");
      expect(mockedGet).toHaveBeenCalledTimes(1);
    });

    it("refresh() never joins a read that was already in flight", async () => {
      mockedGet.mockResolvedValueOnce("before");
      const { result } = renderHook(() => useApi<string>("/r"));
      await waitFor(() => expect(result.current.data).toBe("before"));

      // Another reader starts a slow read; then this one refreshes (after a write).
      let releaseSlow: (v: string) => void = () => {};
      mockedGet.mockImplementationOnce(() => new Promise((r) => (releaseSlow = r)));
      const other = renderHook(() => useApi<string>("/r"));
      mockedGet.mockResolvedValueOnce("after");
      act(() => result.current.refresh());
      await waitFor(() => expect(result.current.data).toBe("after"));
      expect(mockedGet).toHaveBeenCalledTimes(3);

      // The slow, older answer lands last and does not replace the cache.
      await act(async () => releaseSlow("stale"));
      other.unmount();
      mockedGet.mockImplementationOnce(() => new Promise(() => {}));
      const later = renderHook(() => useApi<string>("/r"));
      expect(later.result.current.data).toBe("after");
    });

    it("keeps each signed-in identity's answers apart", async () => {
      mockedGet.mockResolvedValueOnce("for tok");
      const first = renderHook(() => useApi<string>("/me-only"));
      await waitFor(() => expect(first.result.current.data).toBe("for tok"));
      first.unmount();

      auth.token = "someone-else";
      mockedGet.mockImplementationOnce(() => new Promise(() => {}));
      const second = renderHook(() => useApi<string>("/me-only"));
      expect(second.result.current).toMatchObject({ data: null, loading: true });
    });

    it("drops an older answer that lands after a newer one", async () => {
      let releaseOld: (v: string) => void = () => {};
      mockedGet.mockImplementationOnce(() => new Promise((r) => (releaseOld = r)));
      const { result } = renderHook(() => useApi<string>("/race"));
      mockedGet.mockResolvedValueOnce("new");
      act(() => result.current.refresh());
      await waitFor(() => expect(result.current.data).toBe("new"));
      await act(async () => releaseOld("old"));
      expect(result.current.data).toBe("new");
    });
  });
});
