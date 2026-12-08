// S-332: workspace API client tests — URL/method/body shapes locked
// against control-plane workspace_files.go routes.
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => {
  class FakeApiError extends Error {
    status: number;
    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  }
  return {
    FakeApiError,
    get: [] as [string, string][],
    blob: [] as [string, string][],
    post: [] as [string, string, unknown][],
    nextGetResp: null as unknown,
    fetch: vi.fn(),
  };
});

vi.mock("./api", () => ({
  apiGet: async (path: string, token: string) => {
    env.get.push([path, token]);
    if (env.nextGetResp !== null) {
      const r = env.nextGetResp;
      env.nextGetResp = null;
      return r;
    }
    return { path: "/", entries: [] };
  },
  apiGetBlob: async (path: string, token: string) => {
    env.blob.push([path, token]);
    return new Blob(["x"]);
  },
  apiPost: async (path: string, token: string, body: unknown) => {
    env.post.push([path, token, body]);
    return {};
  },
  apiBaseUrl: () => "/api/v1",
  ApiError: env.FakeApiError,
}));

import {
  AgentWakingError,
  copyWorkspace,
  deleteWorkspace,
  downloadWorkspaceFile,
  listWorkspace,
  mkdirWorkspace,
  moveWorkspace,
  uploadWorkspaceFile,
} from "./workspaceApi";

beforeEach(() => {
  env.get = [];
  env.blob = [];
  env.post = [];
  env.nextGetResp = null;
  env.fetch = vi.fn();
  vi.stubGlobal("fetch", env.fetch);
});

describe("listWorkspace", () => {
  it("encodes the directory query", async () => {
    await listWorkspace("ag1", "tok", "notes/2026");
    expect(env.get[0]).toEqual(["/agents/ag1/workspace?path=notes%2F2026", "tok"]);
  });
});

describe("downloadWorkspaceFile", () => {
  it("fetches bytes via the content route", async () => {
    await downloadWorkspaceFile("ag1", "tok", "a b.txt");
    expect(env.blob[0][0]).toBe("/agents/ag1/workspace/content?path=a%20b.txt");
  });
});

describe("uploadWorkspaceFile", () => {
  it("PUTs raw bytes with bearer auth", async () => {
    env.fetch.mockResolvedValue({ ok: true, status: 201 } as Response);
    await uploadWorkspaceFile("ag1", "tok", "out/x.csv", new Blob(["a,b"]));
    const [url, init] = env.fetch.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/agents/ag1/workspace/content?path=out%2Fx.csv");
    expect(init.method).toBe("PUT");
    expect((init.headers as Record<string, string>).Authorization).toBe("Bearer tok");
  });
  it("surfaces server error messages", async () => {
    env.fetch.mockResolvedValue({
      ok: false,
      status: 409,
      statusText: "Conflict",
      json: async () => ({ error: { message: "agent has no running pod" } }),
    } as unknown as Response);
    await expect(uploadWorkspaceFile("ag1", "tok", "x", new Blob([]))).rejects.toThrow(
      "agent has no running pod",
    );
  });
});

describe("mutations", () => {
  it("mkdir/move/copy post the documented bodies", async () => {
    await mkdirWorkspace("ag1", "tok", "new");
    await moveWorkspace("ag1", "tok", "a", "b");
    await copyWorkspace("ag1", "tok", "a", "c");
    expect(env.post[0]).toEqual(["/agents/ag1/workspace/mkdir", "tok", { path: "new" }]);
    expect(env.post[1]).toEqual(["/agents/ag1/workspace/move", "tok", { from: "a", to: "b" }]);
    expect(env.post[2]).toEqual(["/agents/ag1/workspace/copy", "tok", { from: "a", to: "c" }]);
  });
});

describe("deleteWorkspace", () => {
  it("accepts 200 and 204, throws otherwise", async () => {
    env.fetch.mockResolvedValue({ ok: true, status: 204 } as Response);
    await deleteWorkspace("ag1", "tok", "old");
    const [url, init] = env.fetch.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/v1/agents/ag1/workspace?path=old");
    expect(init.method).toBe("DELETE");

    env.fetch.mockResolvedValue({
      ok: false,
      status: 502,
      statusText: "Bad Gateway",
      json: async () => ({}),
    } as unknown as Response);
    await expect(deleteWorkspace("ag1", "tok", "x")).rejects.toThrow();

    env.fetch.mockResolvedValue({
      ok: false,
      status: 409,
      statusText: "Conflict",
      json: async () => ({ error: { message: "agent has no running pod" } }),
    } as unknown as Response);
    await expect(deleteWorkspace("ag1", "tok", "y")).rejects.toThrow("agent has no running pod");
  });
});

describe("uploadWorkspaceFile error bodies", () => {
  it("falls back to statusText when the error body is not JSON", async () => {
    env.fetch.mockResolvedValue({
      ok: false,
      status: 502,
      statusText: "Bad Gateway",
      json: async () => {
        throw new Error("not json");
      },
    } as unknown as Response);
    await expect(uploadWorkspaceFile("ag1", "tok", "x", new Blob([]))).rejects.toThrow("Bad Gateway");
  });

  it("falls back to statusText when the error body is null", async () => {
    env.fetch.mockResolvedValue({
      ok: false,
      status: 400,
      statusText: "Bad Request",
      json: async () => null,
    } as unknown as Response);
    await expect(uploadWorkspaceFile("ag1", "tok", "x", new Blob([]))).rejects.toThrow("Bad Request");
  });
});

describe("empty token", () => {
  it("omits the Authorization header for blank tokens", async () => {
    env.fetch.mockResolvedValue({ ok: true, status: 201 } as Response);
    await uploadWorkspaceFile("ag1", "  ", "x", new Blob([]));
    expect((env.fetch.mock.calls[0][1] as RequestInit).headers).toEqual({});

    env.fetch.mockResolvedValue({ ok: true, status: 204 } as Response);
    await deleteWorkspace("ag1", "", "x");
    expect((env.fetch.mock.calls[1][1] as RequestInit).headers).toEqual({});
  });
});

describe("workspace waking handshake (WS-LEASE)", () => {
  it("listWorkspace throws AgentWakingError on 202 waking", async () => {
    env.nextGetResp = { status: "waking", code: "agent_waking", message: "waking" };
    await expect(listWorkspace("ag1", "tok", "")).rejects.toBeInstanceOf(AgentWakingError);
  });

  it("listWorkspace returns a normal listing untouched", async () => {
    const listing = await listWorkspace("ag1", "tok", "");
    expect(listing.entries).toEqual([]);
  });
});
