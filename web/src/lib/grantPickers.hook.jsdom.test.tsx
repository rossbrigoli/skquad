// S-331: useGrantPickers hook behaviour (dom project) — token vs OIDC
// posture, no-token guard, success state, Error vs non-Error failures,
// and the unmount-before-settle cancellation paths.
import { renderHook, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  token: "tok",
  mode: "token" as string,
  resources: [] as unknown[],
  agents: [] as unknown[],
  fail: null as unknown,
  gatePromise: null as Promise<void> | null,
  gateResolve: null as (() => void) | null,
  gateReject: null as ((e: unknown) => void) | null,
}));

function armGate(): void {
  env.gatePromise = new Promise<void>((resolve, reject) => {
    env.gateResolve = resolve;
    env.gateReject = reject;
  });
}

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: env.token, mode: env.mode, user: { id: "u1" } }),
}));

vi.mock("./api", () => ({
  apiGet: async (path: string) => {
    if (env.gatePromise) await env.gatePromise;
    if (env.fail) throw env.fail;
    if (path === "/squads") return [];
    if (path.startsWith("/registry/")) return env.resources;
    return env.agents;
  },
}));

import { useGrantPickers } from "./grantPickers";

beforeEach(() => {
  env.token = "tok";
  env.mode = "token";
  env.resources = [];
  env.agents = [];
  env.fail = null;
  env.gatePromise = null;
  env.gateResolve = null;
  env.gateReject = null;
});

describe("useGrantPickers", () => {
  it("loads both option sets in token mode", async () => {
    env.resources = [{ id: "r1", name: "R", type: "tool", status: "active" }];
    const { result } = renderHook(() => useGrantPickers());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBe("");
    // Every registry category resolves to the one stub row.
    expect(result.current.resources.length).toBeGreaterThan(0);
  });

  it("works in OIDC mode with no bearer token", async () => {
    env.mode = "oidc";
    env.token = "";
    const { result } = renderHook(() => useGrantPickers());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBe("");
  });

  it("skips loading when token mode has no token", async () => {
    env.token = "";
    const { result } = renderHook(() => useGrantPickers());
    // Guard returns before any fetch: still loading, no error.
    expect(result.current.loading).toBe(true);
    expect(result.current.error).toBe("");
  });

  it("surfaces an Error rejection", async () => {
    env.fail = new Error("registry down");
    const { result } = renderHook(() => useGrantPickers());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBe("registry down");
  });

  it("surfaces a non-Error rejection with the generic message", async () => {
    env.fail = "string failure";
    const { result } = renderHook(() => useGrantPickers());
    await waitFor(() => expect(result.current.loading).toBe(false));
    expect(result.current.error).toBe("failed to load grant options");
  });

  it("ignores the resolved result after unmount (no state update)", async () => {
    armGate();
    const { result, unmount } = renderHook(() => useGrantPickers());
    unmount();
    env.gateResolve!();
    await new Promise((r) => setTimeout(r, 0));
    expect(result.current.loading).toBe(true);
    expect(result.current.error).toBe("");
  });

  it("ignores a rejection after unmount (no state update)", async () => {
    armGate();
    const { result, unmount } = renderHook(() => useGrantPickers());
    unmount();
    env.gateReject!(new Error("late failure"));
    await new Promise((r) => setTimeout(r, 0));
    expect(result.current.loading).toBe(true);
    expect(result.current.error).toBe("");
  });
});
