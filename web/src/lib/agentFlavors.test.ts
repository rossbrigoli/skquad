import { describe, expect, it } from "vitest";

import {
  DEFAULT_AGENT_FLAVOR,
  FALLBACK_AGENT_FLAVORS,
  agentFlavorOf,
  flavorLabel,
  flavorRebuildNote,
  parseAgentFlavors,
} from "./agentFlavors";

// S-294: flavor picker logic — payload normalisation, base fallback,
// labels and the rebuild-note UX hint.

describe("parseAgentFlavors", () => {
  it("passes through a well-formed payload", () => {
    const flavors = parseAgentFlavors({
      flavors: [
        { name: "base", image: "img:1", default: true },
        { name: "node-dev", image: "img@sha256:aa" },
      ],
    });
    expect(flavors.map((f) => f.name)).toEqual(["base", "node-dev"]);
    expect(flavors[1].image).toBe("img@sha256:aa");
  });

  it("falls back to base-only for empty or failed payloads", () => {
    for (const payload of [null, undefined, {}, { flavors: [] }]) {
      expect(parseAgentFlavors(payload)).toEqual(FALLBACK_AGENT_FLAVORS);
    }
  });

  it("always guarantees a base entry, normalises names, dedupes", () => {
    const flavors = parseAgentFlavors({
      flavors: [
        { name: " Node-Dev " },
        { name: "node-dev" },
        { name: "" },
        { name: 42 as unknown as string },
      ],
    });
    expect(flavors.map((f) => f.name)).toEqual(["base", "node-dev"]);
    expect(flavors[0].default).toBe(true);
  });
});

describe("flavor helpers", () => {
  it("agentFlavorOf treats missing/blank flavors as base", () => {
    expect(agentFlavorOf({})).toBe(DEFAULT_AGENT_FLAVOR);
    expect(agentFlavorOf({ flavor: "  " })).toBe(DEFAULT_AGENT_FLAVOR);
    expect(agentFlavorOf(null)).toBe(DEFAULT_AGENT_FLAVOR);
    expect(agentFlavorOf({ flavor: "Node-Dev" })).toBe("node-dev");
  });

  it("flavorLabel humanises names", () => {
    expect(flavorLabel({ name: "base", default: true })).toBe("Base (default)");
    expect(flavorLabel({ name: "node-dev" })).toBe("Node Dev");
    expect(flavorLabel({ name: "full-dev" })).toBe("Full Dev");
  });

  it("flavorRebuildNote only fires on an actual change", () => {
    expect(flavorRebuildNote("base", "")).toBe("");
    expect(flavorRebuildNote("", "base")).toBe("");
    expect(flavorRebuildNote("base", "node-dev")).toContain("node-dev");
    expect(flavorRebuildNote("node-dev", "node-dev")).toBe("");
  });
});
