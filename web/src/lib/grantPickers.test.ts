// S-331: picker-source tests — category fan-out, per-category error
// isolation, MCP tool-snapshot extraction, and squad→agent flattening.
import { describe, expect, it, vi } from "vitest";

const calls = vi.hoisted(() => [] as string[]);
let squadsNull = false;

vi.mock("./api", () => ({
  apiGet: async (path: string) => {
    calls.push(path);
    if (path === "/squads") {
      if (squadsNull) return null;
      return [
        { id: "s1", name: "alpha" },
        { id: "s2", name: "boom" },
        { id: "s3", name: "gamma" },
      ];
    }
    if (path === "/squads/s1/agents") return [{ id: "a1", name: "worker", squad_id: "s1" }];
    if (path === "/squads/s2/agents") throw new Error("squad unreachable");
    if (path === "" + "/squads/s3/agents") return null; // null body ⇒ [] fallback
    if (path === "/registry/tools") {
      return [
        { id: "t1", name: "mcp-one", type: "mcp", status: "active", tools_snapshot: [{ name: "deploy" }, { name: "rollback" }, { nope: 1 }, null, { name: "" }] },
        { id: "t2", name: "plain", type: "rest", status: "active" },
      ];
    }
    if (path === "/registry/git") return null; // null body ⇒ [] fallback
    if (path === "/registry/ssh") {
      // S-349: ssh resources must flow into the grant picker.
      return [
        { id: "ssh1", name: "prod-hosts", type: "ssh", status: "active" },
      ];
    }
    if (path === "/registry/skills") return []; // empty category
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
    expect(t1?.tools).toEqual(["deploy", "rollback"]); // snapshot parsed; junk/null/empty-name entries dropped
    const t2 = opts.find((o) => o.id === "t2");
    expect(t2?.tools).toEqual([]);
  });

  it("a failing or null-bodied category does not blank the others", async () => {
    const opts = await fetchGrantResourceOptions("tok");
    expect(opts.some((o) => o.id === "t1")).toBe(true);
    expect(opts.some((o) => o.id === "g1")).toBe(false); // null body ⇒ no rows
  });

  it("includes ssh resources under the SSH hosts category (S-349)", async () => {
    expect(calls).toContain("/registry/ssh");
    const opts = await fetchGrantResourceOptions("tok");
    const ssh1 = opts.find((o) => o.id === "ssh1");
    expect(ssh1).toMatchObject({ name: "prod-hosts", category: "SSH hosts" });
  });
});

describe("fetchGrantAgentOptions", () => {
  it("flattens squads to agents with squad labels, skipping unreachable and null-bodied squads", async () => {
    const agents = await fetchGrantAgentOptions("tok");
    expect(agents).toEqual([
      { id: "a1", name: "worker", squadName: "alpha" },
    ]);
  });

  it("treats a null squads listing as empty", async () => {
    squadsNull = true;
    try {
      const agents = await fetchGrantAgentOptions("tok");
      expect(agents).toEqual([]);
    } finally {
      squadsNull = false;
    }
  });
});
