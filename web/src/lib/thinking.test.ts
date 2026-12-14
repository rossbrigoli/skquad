import { describe, expect, it } from "vitest";
import {
  DEFAULT_THINKING_LEVEL,
  modelThinkingLevels,
  THINKING_LEVELS,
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
    expect(THINKING_LEVELS.map(thinkingLevelLabel)).toEqual(["Low", "Medium", "High"]);
  });
});

// S-438: model-driven thinking levels.
describe("modelThinkingLevels (S-438)", () => {
  it("keeps declared levels in order and drops junk", () => {
    expect(modelThinkingLevels({ thinking_levels: ["low", "medium", "high"] })).toEqual(["low", "medium", "high"]);
    expect(modelThinkingLevels({ thinking_levels: ["minimal", "low", "low", "turbo", ""] })).toEqual(["minimal", "low"]);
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
