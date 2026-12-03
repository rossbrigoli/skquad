// S-331: picker-source tests — category fan-out, per-category error
// isolation, MCP tool-snapshot extraction, and squad→agent flattening.
import { describe, expect, it, vi } from "vitest";

const calls = vi.hoisted(() => [] as string[]);

vi.mock("./api", () => ({
  apiGet: async (path: string) => {
    calls.push(path);
    if (path === "/squads") {
      return [
        { id: "s1", name: "alpha" },
        { id: "s2", name: "boom" },
        { id: "s3", name: "gamma" },
      ];
    }
    if (path === "/squads/s1/agents") return [{ id: "a1", name: "worker", squad_id: "s1" }];
    if (path === "/squads/s2/agents") throw new Error("squad unreachable");
    if (path === "/squads/s3/agents") return [{ id: "a3", name: "scout", squad_id: "s3" }];
    if (path === "/registry/tools") {
      return [
        { id: "t1", name: "mcp-one", type: "mcp", status: "active", tools_snapshot: [{ name: "deploy" }, { name: "rollback" }, { nope: 1 }] },
        { id: "t2", name: "plain", type: "rest", status: "active" },
      ];
    }
    if (path === "/registry/git") return [{ id: "g1", name: "repo", type: "git", status: "active", risk_tier: "high" }];
    throw new Error(`unexpected path ${path}`);
  },
}));

import { fetchGrantAgentOptions, fetchGrantResourceOptions } from "./grantPickers";

describe("fetchGrantResourceOptions", () => {
  it("fans out over every registry category and merges", async () => {
    const opts = await fetchGrantResourceOptions("tok");
    expect(calls).toContain("/registry/tools");
    expect(calls).toContain("/registry/git");
    const t1 = opts.find((o) => o.id === "t1");
    expect(t1).toMatchObject({ name: "mcp-one", category: "Tools" });
    expect(t1?.tools).toEqual(["deploy", "rollback"]); // snapshot parsed, junk entries dropped
    const t2 = opts.find((o) => o.id === "t2");
    expect(t2?.tools).toEqual([]);
    const g1 = opts.find((o) => o.id === "g1");
    expect(g1).toMatchObject({ category: "Git repos", riskTier: "high" });
  });

  it("a failing category does not blank the others", async () => {
    const opts = await fetchGrantResourceOptions("tok");
    expect(opts.some((o) => o.id === "t1")).toBe(true);
    expect(opts.some((o) => o.id === "g1")).toBe(true);
  });
});

describe("fetchGrantAgentOptions", () => {
  it("flattens squads to agents with squad labels, skipping unreachable squads", async () => {
    const agents = await fetchGrantAgentOptions("tok");
    expect(agents).toEqual([
      { id: "a1", name: "worker", squadName: "alpha" },
      { id: "a3", name: "scout", squadName: "gamma" },
    ]);
  });
});
