// S-189: jsdom behaviour tests for the auth provider (previously ~22%
// statements / 5% branches). Covers: token-mode bootstrap from
// localStorage, /auth/me success + failure, setToken persistence,
// logout in both modes, OIDC session bootstrap (S-427: /auth/config and
// /proxy/auth/me together), config fallback, and
// the useAuth guard outside the provider.
import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { TokenProvider, useAuth, type AuthMode } from "./auth";
import { setApiBaseOverride } from "./api";

const TOKEN_KEY = "***";

function json(body: unknown, ok = true) {
  return { ok, status: ok ? 200 : 500, json: async () => body };
}

function route(routes: Record<string, ReturnType<typeof json> | Error | string>) {
  return vi.fn(async (input: RequestInfo | URL) => {
    const url = String(input);
    for (const [key, value] of Object.entries(routes)) {
      if (url.includes(key)) {
        if (typeof value === "string") throw value; // non-Error rejection
        if (value instanceof Error) throw value;
        return value;
      }
    }
    return json({ error: `unmatched ${url}` }, false);
  });
}

function wrapper({ children }: { readonly children: React.ReactNode }) {
  return <TokenProvider>{children}</TokenProvider>;
}

beforeEach(() => {
  window.localStorage.clear();
  setApiBaseOverride(null);
});

afterEach(() => {
  vi.unstubAllGlobals();
  setApiBaseOverride(null);
});

describe("TokenProvider — token mode", () => {
  it("bootstraps a saved token and resolves the user via /auth/me", async () => {
    window.localStorage.setItem(TOKEN_KEY, "saved-tok");
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "token" }),
        "/auth/me": json({ id: "u1", name: "Ross", role: "platform_admin" }),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.user?.name).toBe("Ross"));
    expect(result.current.mode).toBe("token");
    expect(result.current.token).toBe("saved-tok");
    expect(result.current.authed).toBe(true);
    expect(result.current.loading).toBe(false);
  });

  it("falls back to token mode when /auth/config is unreachable", async () => {
    vi.stubGlobal("fetch", route({ "/auth/config": new Error("down") }));
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.mode).toBe("token");
    expect(result.current.authed).toBe(false);
  });

  it("treats a non-ok /auth/config as token mode", async () => {
    vi.stubGlobal("fetch", route({ "/auth/config": json({}, false) }));
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.mode).toBe("token");
  });

  it("treats an unknown config mode as token mode", async () => {
    vi.stubGlobal("fetch", route({ "/auth/config": json({ mode: "magic" }) }));
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.mode).toBe("token");
  });

  it("maps a non-Error /auth/me throw to 'authentication failed'", async () => {
    window.localStorage.setItem(TOKEN_KEY, "stale");
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "token" }),
        "/auth/me": "weird-failure",
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.error).toBe("authentication failed"));
    expect(result.current.user).toBeNull();
  });

  it("surfaces /auth/me failures as an error with no user", async () => {
    window.localStorage.setItem(TOKEN_KEY, "stale");
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "token" }),
        "/auth/me": new Error("401 unauthorized"),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.error).toBe("401 unauthorized"));
    expect(result.current.user).toBeNull();
  });

  it("setToken persists to localStorage and re-resolves the user", async () => {
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "token" }),
        "/auth/me": json({ id: "u2" }),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.loading).toBe(false));
    result.current.setToken("fresh-tok");
    expect(window.localStorage.getItem(TOKEN_KEY)).toBe("fresh-tok");
    await waitFor(() => expect(result.current.user?.id).toBe("u2"));
  });

  it("logout clears the token, storage and user", async () => {
    window.localStorage.setItem(TOKEN_KEY, "bye");
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "token" }),
        "/auth/me": json({ id: "u1" }),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.user?.id).toBe("u1"));
    result.current.logout();
    expect(window.localStorage.getItem(TOKEN_KEY)).toBeNull();
    await waitFor(() => expect(result.current.user).toBeNull());
    expect(result.current.token).toBe("");
    expect(result.current.authed).toBe(false);
  });

  it("clears the user immediately when the token is emptied", async () => {
    window.localStorage.setItem(TOKEN_KEY, "x");
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "token" }),
        "/auth/me": json({ id: "u1" }),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.user?.id).toBe("u1"));
    result.current.setToken("");
    await waitFor(() => expect(result.current.user).toBeNull());
  });
});

describe("TokenProvider — OIDC mode", () => {
  function status(code: number, body: unknown = {}) {
    return { ok: code >= 200 && code < 300, status: code, json: async () => body };
  }

  it("asks for the mode and the user together and signs in from /proxy/auth/me", async () => {
    const fetchMock = route({
      "/auth/config": json({ mode: "oidc" }),
      "/proxy/auth/me": json({ id: "oidc-1", name: "SSO User" }),
    });
    vi.stubGlobal("fetch", fetchMock);
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.user?.name).toBe("SSO User"));
    expect(result.current.mode).toBe<AuthMode>("oidc");
    expect(result.current.token).toBe("");
    expect(result.current.authed).toBe(true);
    expect(result.current.loading).toBe(false);
    // S-427: two requests in all, no /auth/session round trip.
    const urls = fetchMock.mock.calls.map((c) => String(c[0]));
    expect(urls).toEqual(expect.arrayContaining(["/auth/config", "/proxy/auth/me"]));
    expect(urls.some((u) => u.includes("/auth/session"))).toBe(false);
    expect(urls).toHaveLength(2);
  });

  it("never reports a signed-out state before the session answer (S-427)", async () => {
    let resolveMe: (v: ReturnType<typeof json>) => void = () => {};
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/auth/config")) return json({ mode: "oidc" });
      if (url.includes("/proxy/auth/me")) return new Promise((res) => { resolveMe = res; });
      return json({}, false);
    });
    vi.stubGlobal("fetch", fetchMock);
    const seen: Array<{ loading: boolean; authed: boolean }> = [];
    const { result } = renderHook(
      () => {
        const value = useAuth();
        seen.push({ loading: value.loading, authed: value.authed });
        return value;
      },
      { wrapper },
    );
    await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
    await new Promise((r) => setTimeout(r, 20));
    expect(result.current.loading).toBe(true);
    resolveMe(json({ id: "oidc-2", name: "Later" }));
    await waitFor(() => expect(result.current.user?.id).toBe("oidc-2"));
    // Loading only ever ends signed in: the login screen never flashed.
    expect(seen.filter((s) => !s.loading).every((s) => s.authed)).toBe(true);
  });

  it("stays signed out without an error when the proxy answers 401", async () => {
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "oidc" }),
        "/proxy/auth/me": status(401),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => {
      expect(result.current.mode).toBe("oidc");
      expect(result.current.loading).toBe(false);
    });
    expect(result.current.user).toBeNull();
    expect(result.current.authed).toBe(false);
    expect(result.current.error).toBe("");
  });

  it("reports other session answers as an error", async () => {
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "oidc" }),
        "/proxy/auth/me": status(502),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.error).toBe("session check failed (502)"));
    expect(result.current.user).toBeNull();
  });

  it("records session network errors", async () => {
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "oidc" }),
        "/proxy/auth/me": new Error("dex unreachable"),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.error).toBe("dex unreachable"));
    expect(result.current.user).toBeNull();
  });

  it("maps a non-Error session failure to 'session check failed'", async () => {
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "oidc" }),
        "/proxy/auth/me": "plain-string-failure",
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.error).toBe("session check failed"));
  });

  it("logout in OIDC mode navigates to /auth/logout", async () => {
    const assign = vi.fn();
    Object.defineProperty(window, "location", {
      configurable: true,
      writable: true,
      value: { href: "", assign, reload: vi.fn() },
    });
    vi.stubGlobal(
      "fetch",
      route({
        "/auth/config": json({ mode: "oidc" }),
        "/proxy/auth/me": json({ id: "oidc-1" }),
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(result.current.user?.id).toBe("oidc-1"));
    result.current.logout();
    expect(assign).toHaveBeenCalledWith("/auth/logout");
  });
});

describe("TokenProvider — token mode waits for the mode (S-427)", () => {
  it("keeps loading until /auth/config answers, even with no saved token", async () => {
    let resolveConfig: (v: ReturnType<typeof json>) => void = () => {};
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.includes("/auth/config")) return new Promise((res) => { resolveConfig = res; });
        return { ok: false, status: 501, json: async () => ({}) };
      }),
    );
    const { result } = renderHook(() => useAuth(), { wrapper });
    await new Promise((r) => setTimeout(r, 20));
    expect(result.current.loading).toBe(true);
    resolveConfig(json({ mode: "token" }));
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.authed).toBe(false);
  });
});

describe("useAuth guard", () => {
  it("throws outside the provider", () => {
    expect(() => renderHook(() => useAuth())).toThrow(
      "useAuth must be used inside TokenProvider",
    );
  });
});

// S-189 branch coverage: unmount-while-in-flight exercises the cancelled
// guards in both bootstrap paths (state must not be applied post-unmount).
describe("TokenProvider — cancellation", () => {
  it("ignores /auth/me resolution after unmount (token mode)", async () => {
    window.localStorage.setItem(TOKEN_KEY, "saved-token");
    let resolveMe: (v: ReturnType<typeof json>) => void = () => {};
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/auth/config")) return json({ mode: "token" });
      if (url.includes("/auth/me")) return new Promise((res) => { resolveMe = res; });
      return json({}, false);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { unmount, result } = renderHook(() => useAuth(), { wrapper });
    // Unmount while /auth/me is still pending.
    unmount();
    resolveMe(json({ id: "u1", name: "late", email: "late@x" }));
    await new Promise((r) => setTimeout(r, 0));
    expect(result.current.user).toBeNull();
  });

  it("ignores the session answer after unmount (OIDC mode)", async () => {
    let resolveMe: (v: ReturnType<typeof json>) => void = () => {};
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/auth/config")) return json({ mode: "oidc" });
      if (url.includes("/proxy/auth/me")) return new Promise((res) => { resolveMe = res; });
      return json({}, false);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { unmount, result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(fetchMock.mock.calls.length).toBeGreaterThan(1));
    unmount();
    resolveMe(json({ id: "oidc-late", name: "late", email: "l@x" }));
    await new Promise((r) => setTimeout(r, 0));
    expect(result.current.user).toBeNull();
  });

  it("ignores session errors arriving after unmount", async () => {
    let rejectMe: (e: Error) => void = () => {};
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/auth/config")) return json({ mode: "oidc" });
      if (url.includes("/proxy/auth/me")) return new Promise((_res, rej) => { rejectMe = rej; });
      return json({}, false);
    });
    vi.stubGlobal("fetch", fetchMock);

    const { unmount, result } = renderHook(() => useAuth(), { wrapper });
    await waitFor(() => expect(fetchMock.mock.calls.length).toBeGreaterThan(1));
    unmount();
    rejectMe(new Error("late network failure"));
    await new Promise((r) => setTimeout(r, 0));
    expect(result.current.error).toBe("");
  });
});
