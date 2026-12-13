// S-390: the shared built-in grant state. The page suite covers the UI
// flows; this pins the hook's ordering rules (a read that started before a
// write never overwrites the write's answer) and its guards.
import { act, renderHook, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const api = vi.hoisted(() => ({
  gets: [] as (() => Promise<unknown>)[],
  puts: [] as unknown[],
  putAnswer: null as (() => Promise<unknown>) | null,
}));

vi.mock("./api", () => ({
  apiGet: async () => {
    const next = api.gets.shift();
    if (!next) throw Object.assign(new Error("no answer queued"), { status: 500 });
    return next();
  },
  apiPut: async (_path: string, _token: string, body: unknown) => {
    api.puts.push(body);
    if (!api.putAnswer) throw new Error("no answer queued");
    return api.putAnswer();
  },
}));

import { useBuiltinGrants } from "./useBuiltinGrants";

function view(granted: string[], etag: string) {
  return {
    agent_id: "a1",
    groups: [{ key: "files", label: "File Permissions", tools: [{ name: "read", granted: granted.includes("read"), enabled: true }] }],
    granted,
    etag,
  };
}

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

beforeEach(() => {
  api.gets = [];
  api.puts = [];
  api.putAnswer = null;
});

describe("useBuiltinGrants", () => {
  it("keeps a write's answer over a read that started before it", async () => {
    api.gets.push(async () => view([], "e1"));
    const { result, rerender } = renderHook(({ k }) => useBuiltinGrants("a1", "tok", k), { initialProps: { k: "x" } });
    await waitFor(() => expect(result.current.view?.etag).toBe("e1"));

    // A reload starts (the resource grants changed) and hangs ...
    const slow = deferred<unknown>();
    api.gets.push(() => slow.promise);
    rerender({ k: "y" });
    // ... while a write lands.
    api.putAnswer = async () => view(["read"], "e2");
    await act(async () => {
      await result.current.apply({ add: ["read"], remove: [] });
    });
    expect(result.current.view?.etag).toBe("e2");
    // The stale read resolves afterwards and is dropped.
    await act(async () => {
      slow.resolve(view([], "e1"));
      await slow.promise;
    });
    expect(result.current.view?.etag).toBe("e2");
    expect(result.current.busy).toBe(false);
  });

  it("defers a read asked for during a write until the write settles, so a pre-write GET never wins", async () => {
    api.gets.push(async () => view([], "e1"));
    const { result, rerender } = renderHook(({ k }) => useBuiltinGrants("a1", "tok", k), { initialProps: { k: "x" } });
    await waitFor(() => expect(result.current.view?.etag).toBe("e1"));

    const put = deferred<unknown>();
    api.putAnswer = () => put.promise;
    let write!: Promise<void>;
    act(() => {
      write = result.current.apply({ add: ["read"], remove: [] });
    });
    await waitFor(() => expect(result.current.busy).toBe(true));
    // The resource grants change while the PUT is in flight. Were the
    // GET sent now, it could be served before the PUT commits and answer
    // the old set first: it must wait.
    api.gets.push(async () => view([], "e1-stale"));
    rerender({ k: "y" });
    await act(async () => {
      await Promise.resolve();
    });
    expect(api.gets).toHaveLength(1);
    // The write lands; the deferred read then runs and reads post-write.
    api.gets = [async () => view(["read"], "e3")];
    await act(async () => {
      put.resolve(view(["read"], "e2"));
      await write;
    });
    await waitFor(() => expect(result.current.view?.etag).toBe("e3"));
    expect(result.current.view?.granted).toEqual(["read"]);
    expect(api.gets).toHaveLength(0);
  });

  it("ignores a second apply while one is in flight, and apply before the first read", async () => {
    const first = deferred<unknown>();
    api.gets.push(() => first.promise);
    const { result } = renderHook(() => useBuiltinGrants("a1", "tok", ""));
    // No view yet: nothing to build a write from.
    await act(async () => {
      await result.current.apply({ add: ["read"], remove: [] });
    });
    expect(api.puts).toHaveLength(0);
    await act(async () => {
      first.resolve(view([], "e1"));
      await first.promise;
    });
    const put = deferred<unknown>();
    api.putAnswer = () => put.promise;
    let one!: Promise<void>;
    act(() => {
      one = result.current.apply({ add: ["read"], remove: [] });
    });
    await waitFor(() => expect(result.current.busy).toBe(true));
    await act(async () => {
      await result.current.apply({ add: [], remove: ["read"] });
    });
    expect(api.puts).toHaveLength(1);
    await act(async () => {
      put.resolve(view(["read"], "e2"));
      await one;
    });
    expect(result.current.view?.granted).toEqual(["read"]);
  });

  it("reports a read failure that is not an Error with a generic message and status 0", async () => {
    api.gets.push(async () => {
      throw "weird";
    });
    const { result } = renderHook(() => useBuiltinGrants("a1", "tok", ""));
    await waitFor(() => expect(result.current.error).toBe("request failed"));
    expect(result.current.errorStatus).toBe(0);
    expect(result.current.view).toBeNull();
  });

  it("a failed write rethrows, keeps the view, and calls no onChanged", async () => {
    api.gets.push(async () => view([], "e1"));
    const onChanged = vi.fn();
    const { result } = renderHook(() => useBuiltinGrants("a1", "tok", "", onChanged));
    await waitFor(() => expect(result.current.view?.etag).toBe("e1"));
    api.putAnswer = async () => {
      throw Object.assign(new Error("forbidden"), { status: 403 });
    };
    await act(async () => {
      await expect(result.current.apply({ add: ["read"], remove: [] })).rejects.toThrow("forbidden");
    });
    expect(result.current.view?.etag).toBe("e1");
    expect(onChanged).not.toHaveBeenCalled();
  });
});
