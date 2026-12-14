// S-427: the useApi answer cache.
import { afterEach, describe, expect, it } from "vitest";

import { apiCacheKey, clearApiCache, fetchShared, readApiCache } from "./apiCache";

afterEach(() => clearApiCache());

function deferred<T>() {
  let resolve: (v: T) => void = () => {};
  let reject: (e: unknown) => void = () => {};
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe("apiCache", () => {
  it("keys answers by identity and path", () => {
    expect(apiCacheKey("u1", "/x")).not.toBe(apiCacheKey("u2", "/x"));
    expect(apiCacheKey("u1", "/x")).not.toBe(apiCacheKey("u1", "/y"));
  });

  it("caches an answer and shares an in-flight request", async () => {
    const key = apiCacheKey("u", "/a");
    const d = deferred<string>();
    let calls = 0;
    const fetcher = () => {
      calls += 1;
      return d.promise;
    };
    const one = fetchShared(key, fetcher);
    const two = fetchShared(key, fetcher);
    d.resolve("A");
    expect(await one).toBe("A");
    expect(await two).toBe("A");
    expect(calls).toBe(1);
    expect(readApiCache(key)).toBe("A");
  });

  it("starts a new request when forced, and keeps the newer answer", async () => {
    const key = apiCacheKey("u", "/b");
    const old = deferred<string>();
    const fresh = deferred<string>();
    const first = fetchShared(key, () => old.promise);
    const second = fetchShared(key, () => fresh.promise, true);
    fresh.resolve("new");
    await second;
    old.resolve("old");
    await first;
    expect(readApiCache(key)).toBe("new");
  });

  it("caches nothing for a failed request and lets the next one through", async () => {
    const key = apiCacheKey("u", "/c");
    await expect(fetchShared(key, () => Promise.reject(new Error("boom")))).rejects.toThrow("boom");
    expect(readApiCache(key)).toBeUndefined();
    await expect(fetchShared(key, () => Promise.resolve("ok"))).resolves.toBe("ok");
  });

  it("holds at most 200 answers, dropping the least recently written", async () => {
    for (let i = 0; i < 201; i++) {
      await fetchShared(apiCacheKey("u", `/p${i}`), () => Promise.resolve(i));
    }
    expect(readApiCache(apiCacheKey("u", "/p0"))).toBeUndefined();
    expect(readApiCache(apiCacheKey("u", "/p1"))).toBe(1);
    expect(readApiCache(apiCacheKey("u", "/p200"))).toBe(200);
  });
});
