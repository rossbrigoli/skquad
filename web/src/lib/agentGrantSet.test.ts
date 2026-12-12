import { beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentPermission } from "./api";

const env = vi.hoisted(() => ({
  getResult: [] as unknown,
  getThrow: null as unknown,
  gets: [] as string[],
  puts: [] as { path: string; body: unknown }[],
  putThrow: null as unknown,
}));

vi.mock("./api", () => ({
  apiGet: async (path: string) => {
    env.gets.push(path);
    if (env.getThrow) throw env.getThrow;
    return env.getResult;
  },
  apiPut: async (path: string, _token: string, body: unknown) => {
    env.puts.push({ path, body });
    if (env.putThrow) throw env.putThrow;
    return {};
  },
}));

import {
  GrantAlreadyHeldError,
  grantEntry,
  readCurrentGrants,
  revokeAgentGrant,
  sameGrant,
  withAddedGrant,
  withEditedGrant,
  withoutGrant,
} from "./agentGrantSet";

const perm = (over: Partial<AgentPermission>): AgentPermission =>
  ({ id: "g", agent_id: "ag1", resource_type: "skill", resource_id: "x", ...over }) as AgentPermission;

beforeEach(() => {
  env.getResult = [];
  env.getThrow = null;
  env.gets = [];
  env.puts = [];
  env.putThrow = null;
});

describe("grant set helpers", () => {
  it("sameGrant matches on canonical type and id (api = rest)", () => {
    expect(sameGrant({ resource_type: "api", resource_id: "r1" }, { resource_type: "rest", resource_id: "r1" })).toBe(true);
    expect(sameGrant({ resource_type: "rest", resource_id: "r1" }, { resource_type: "rest", resource_id: "r2" })).toBe(false);
    expect(sameGrant({ resource_type: "mcp", resource_id: "r1" }, { resource_type: "web", resource_id: "r1" })).toBe(false);
  });

  it("grantEntry keeps non-empty constraints and drops empty ones", () => {
    expect(grantEntry(perm({ resource_type: "rest", resource_id: "r1", constraints: { methods: ["GET"] } }))).toEqual({
      resource_type: "rest",
      resource_id: "r1",
      constraints: { methods: ["GET"] },
    });
    expect(grantEntry(perm({ constraints: {} }))).toEqual({ resource_type: "skill", resource_id: "x" });
    expect(grantEntry(perm({ constraints: null }))).toEqual({ resource_type: "skill", resource_id: "x" });
  });

  it("withoutGrant drops only the target, matching the api alias, and keeps constraints", () => {
    const current = [
      perm({ id: "1", resource_type: "rest", resource_id: "r1" }),
      perm({ id: "2", resource_type: "git", resource_id: "g1", constraints: { allow_push: true } }),
      perm({ id: "3", resource_type: "mcp", resource_id: "r1" }),
    ];
    expect(withoutGrant(current, { resource_type: "api", resource_id: "r1" })).toEqual([
      { resource_type: "git", resource_id: "g1", constraints: { allow_push: true } },
      { resource_type: "mcp", resource_id: "r1" },
    ]);
  });
});

describe("withAddedGrant", () => {
  it("appends the new grant after every current one, constraints kept", () => {
    const current = [perm({ id: "1", resource_type: "git", resource_id: "g1", constraints: { allow_push: true } })];
    expect(withAddedGrant(current, { resource_type: "mcp", resource_id: "br1" })).toEqual([
      { resource_type: "git", resource_id: "g1", constraints: { allow_push: true } },
      { resource_type: "mcp", resource_id: "br1" },
    ]);
  });

  it("throws GrantAlreadyHeldError, api = rest, when the set already holds it", () => {
    const current = [perm({ id: "1", resource_type: "rest", resource_id: "r1", constraints: { methods: ["GET"] } })];
    expect(() => withAddedGrant(current, { resource_type: "api", resource_id: "r1", constraints: { methods: ["POST"] } })).toThrow(
      GrantAlreadyHeldError,
    );
    expect(() => withAddedGrant(current, { resource_type: "api", resource_id: "r1" })).toThrow(/nothing was changed/);
    // Same id, other type: a different grant.
    expect(withAddedGrant(current, { resource_type: "git", resource_id: "r1" })).toHaveLength(2);
  });
});

describe("withEditedGrant", () => {
  it("runs only the target through edit; the rest keep their constraints", () => {
    const current = [
      perm({ id: "1", resource_type: "rest", resource_id: "r1", constraints: { methods: ["GET"] } }),
      perm({ id: "2", resource_type: "git", resource_id: "g1", constraints: { allow_push: true } }),
    ];
    const got = withEditedGrant(current, { resource_type: "api", resource_id: "r1" }, (p) => ({
      resource_type: p.resource_type,
      resource_id: p.resource_id,
      constraints: { methods: ["POST"] },
    }));
    expect(got).toEqual([
      { resource_type: "rest", resource_id: "r1", constraints: { methods: ["POST"] } },
      { resource_type: "git", resource_id: "g1", constraints: { allow_push: true } },
    ]);
  });

  it("throws when the target is no longer held", () => {
    const edit = vi.fn();
    expect(() => withEditedGrant([perm({ resource_type: "git", resource_id: "g1" })], { resource_type: "rest", resource_id: "g1" }, edit)).toThrow(
      "this grant no longer exists (it was revoked meanwhile); nothing was changed",
    );
    expect(edit).not.toHaveBeenCalled();
  });
});

describe("readCurrentGrants", () => {
  it("reads the agent's permissions and drops legacy ai_provider rows", async () => {
    env.getResult = [perm({ id: "1" }), perm({ id: "2", resource_type: "ai_provider" as AgentPermission["resource_type"] })];
    const got = await readCurrentGrants("ag1", "tok");
    expect(env.gets).toEqual(["/agents/ag1/permissions"]);
    expect(got.map((p) => p.id)).toEqual(["1"]);
  });

  it("throws, saying nothing changed, when the read fails or is not a list", async () => {
    env.getThrow = new Error("503 unavailable");
    await expect(readCurrentGrants("ag1", "tok")).rejects.toThrow(
      "could not load this agent's current grants: 503 unavailable; nothing was changed",
    );
    env.getThrow = "weird";
    await expect(readCurrentGrants("ag1", "tok")).rejects.toThrow("could not load this agent's current grants; nothing was changed");
    env.getThrow = null;
    env.getResult = null;
    await expect(readCurrentGrants("ag1", "tok")).rejects.toThrow(/nothing was changed/);
  });
});

describe("revokeAgentGrant", () => {
  it("PUTs the fresh set minus the target, so grants added since the caller's copy survive", async () => {
    env.getResult = [
      perm({ id: "1", resource_type: "rest", resource_id: "r1" }),
      perm({ id: "new", resource_type: "mcp", resource_id: "br1" }),
    ];
    await revokeAgentGrant("ag1", "tok", { resource_type: "api", resource_id: "r1" });
    expect(env.puts).toEqual([{ path: "/agents/ag1/permissions", body: [{ resource_type: "mcp", resource_id: "br1" }] }]);
  });

  it("writes nothing when the fresh read fails", async () => {
    env.getThrow = new Error("down");
    await expect(revokeAgentGrant("ag1", "tok", { resource_type: "skill", resource_id: "x" })).rejects.toThrow(/down/);
    expect(env.puts).toEqual([]);
  });

  it("propagates a PUT failure", async () => {
    env.getResult = [perm({})];
    env.putThrow = new Error("409 conflict");
    await expect(revokeAgentGrant("ag1", "tok", { resource_type: "skill", resource_id: "x" })).rejects.toThrow("409 conflict");
  });
});
