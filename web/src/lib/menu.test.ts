import { describe, expect, it } from "vitest";
import { agentDetailActive, agentHref, navItemActive, squadIdFromPath } from "./menu";

describe("squadIdFromPath", () => {
  it("extracts the squad id inside a squad route", () => {
    expect(squadIdFromPath("/squads/abc")).toBe("abc");
    expect(squadIdFromPath("/squads/abc/board")).toBe("abc");
    expect(squadIdFromPath("/squads/abc/agents/a1")).toBe("abc");
  });

  it("returns empty for the squads index and non-squad routes", () => {
    expect(squadIdFromPath("/squads")).toBe("");
    expect(squadIdFromPath("/dashboard")).toBe("");
    expect(squadIdFromPath("")).toBe("");
  });
});

describe("agentDetailActive", () => {
  it("is true on an agent's own pages", () => {
    expect(agentDetailActive("/squads/s1/agents/a1")).toBe(true);
    expect(agentDetailActive("/squads/s1/agents/a1/anything")).toBe(true);
  });

  it("is false on the squad's Agents tab and elsewhere", () => {
    expect(agentDetailActive("/squads/s1/agents")).toBe(false);
    expect(agentDetailActive("/squads/s1")).toBe(false);
    expect(agentDetailActive("/agents")).toBe(false);
  });
});

describe("navItemActive (S-397 flat menu)", () => {
  it("highlights Agents on the directory and on agent pages", () => {
    expect(navItemActive("/agents", "/agents")).toBe(true);
    expect(navItemActive("/squads/s1/agents/a1", "/agents")).toBe(true);
    expect(navItemActive("/squads/s1/agents/a1", "/squads")).toBe(false);
  });

  it("highlights Squads on every other squad route, including its Agents tab", () => {
    expect(navItemActive("/squads", "/squads")).toBe(true);
    expect(navItemActive("/squads/s1/board", "/squads")).toBe(true);
    expect(navItemActive("/squads/s1/agents", "/squads")).toBe(true);
    expect(navItemActive("/squads/s1/agents", "/agents")).toBe(false);
  });

  it("matches other items by path segment, not by prefix", () => {
    expect(navItemActive("/costs", "/costs")).toBe(true);
    expect(navItemActive("/settings/models", "/settings")).toBe(true);
    expect(navItemActive("/agentsx", "/agents")).toBe(false);
    expect(navItemActive("/dashboard", "/inbox")).toBe(false);
  });
});

describe("agentHref", () => {
  it("builds the agent page route", () => {
    expect(agentHref("s1", "a1")).toBe("/squads/s1/agents/a1");
  });
});
