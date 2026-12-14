import { describe, expect, it } from "vitest";
import {
  DEFAULT_THINKING_LEVEL,
  LEGACY_THINKING_LEVELS,
  modelDefaultThinkingLevel,
  modelThinkingLevels,
  resolveThinkingLevel,
  thinkingLevelLabel,
} from "./thinking";

describe("resolveThinkingLevel (S-178)", () => {
  it("passes through valid levels", () => {
    expect(resolveThinkingLevel("low")).toBe("low");
    expect(resolveThinkingLevel("medium")).toBe("medium");
    expect(resolveThinkingLevel("high")).toBe("high");
  });

  it("normalizes case and whitespace", () => {
    expect(resolveThinkingLevel("  HIGH  ")).toBe("high");
    expect(resolveThinkingLevel("Medium")).toBe("medium");
  });

  it("defaults to the median (medium) for unset/unknown values", () => {
    expect(resolveThinkingLevel(undefined)).toBe("medium");
    expect(resolveThinkingLevel("")).toBe("medium");
    expect(resolveThinkingLevel("turbo")).toBe("medium");
    expect(resolveThinkingLevel(null)).toBe("medium");
    expect(resolveThinkingLevel(42)).toBe("medium");
    expect(DEFAULT_THINKING_LEVEL).toBe("medium");
  });
});

describe("thinkingLevelLabel (S-178)", () => {
  it("capitalizes each level", () => {
    expect(LEGACY_THINKING_LEVELS.map(thinkingLevelLabel)).toEqual(["Low", "Medium", "High"]);
    expect(thinkingLevelLabel("xhigh")).toBe("Xhigh");
  });
});

// S-438: model-driven thinking levels.
describe("modelThinkingLevels (S-438)", () => {
  it("keeps declared levels in order and drops junk", () => {
    expect(modelThinkingLevels({ thinking_levels: ["low", "medium", "high"] })).toEqual(["low", "medium", "high"]);
    expect(modelThinkingLevels({ thinking_levels: ["minimal", "low", "low", "turbo!!", ""] })).toEqual(["minimal", "low"]);
  });

  it("accepts model-defined tokens beyond the legacy vocabulary (0082)", () => {
    expect(modelThinkingLevels({ thinking_levels: ["low", "medium", "high", "xhigh", "max"] })).toEqual([
      "low",
      "medium",
      "high",
      "xhigh",
      "max",
    ]);
  });

  it("returns [] for models without a thinking knob", () => {
    expect(modelThinkingLevels({ thinking_levels: [] })).toEqual([]);
    expect(modelThinkingLevels({ thinking_levels: null })).toEqual([]);
    expect(modelThinkingLevels(undefined)).toEqual([]);
  });
});

describe("resolveThinkingLevel with model levels (S-438)", () => {
  it("prefers the allowed set and falls back to its median", () => {
    expect(resolveThinkingLevel("high", ["minimal", "low", "high"])).toBe("high");
    expect(resolveThinkingLevel("medium", ["minimal", "low", "high"])).toBe("low");
    expect(resolveThinkingLevel("", ["low", "high"])).toBe("low");
  });

  it("keeps legacy behavior when the model set is unknown", () => {
    expect(resolveThinkingLevel("medium")).toBe("medium");
    expect(resolveThinkingLevel("turbo", [])).toBe("medium");
  });
});

// 0082: model-registered default pre-selection.
describe("modelDefaultThinkingLevel (0082)", () => {
  it("returns the default only when it is one of the model's levels", () => {
    expect(modelDefaultThinkingLevel({ thinking_levels: ["low", "medium", "high", "xhigh", "max"], default_thinking_level: "medium" })).toBe("medium");
    expect(modelDefaultThinkingLevel({ thinking_levels: ["low", "high"], default_thinking_level: "medium" })).toBeNull();
    expect(modelDefaultThinkingLevel({ thinking_levels: ["low"], default_thinking_level: "" })).toBeNull();
    expect(modelDefaultThinkingLevel(null)).toBeNull();
  });

  it("resolveThinkingLevel falls back to the model default before the median", () => {
    expect(resolveThinkingLevel("", ["low", "medium", "high", "xhigh", "max"], "xhigh")).toBe("xhigh");
    expect(resolveThinkingLevel("gone", ["low", "medium", "high"], "high")).toBe("high");
    expect(resolveThinkingLevel("high", ["low", "medium", "high", "xhigh", "max"], "low")).toBe("high");
    expect(resolveThinkingLevel("", ["low", "medium", "high"], null)).toBe("medium");
  });
});
