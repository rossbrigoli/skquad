import { describe, expect, it } from "vitest";
import type { AIModel } from "./aimodels";
import { agentModelInfo, browserIndicator, contextUsage, formatTokensShort } from "./agentView";

describe("formatTokensShort", () => {
  it("abbreviates thousands and millions, dropping a trailing .0", () => {
    expect(formatTokensShort(950)).toBe("950");
    expect(formatTokensShort(42_100)).toBe("42.1k");
    expect(formatTokensShort(200_000)).toBe("200k");
    expect(formatTokensShort(1_250_000)).toBe("1.3M");
    expect(formatTokensShort(1_000_000)).toBe("1M");
  });
});

describe("contextUsage", () => {
  it("measures the last turn against the window", () => {
    expect(contextUsage(42_100, 200_000)).toMatchObject({ label: "42.1k / 200k", level: "ok" });
    expect(contextUsage(42_100, 200_000).ratio).toBeCloseTo(0.2105);
    expect(contextUsage(160_000, 200_000).level).toBe("warn");
    expect(contextUsage(190_000, 200_000).level).toBe("high");
    expect(contextUsage(250_000, 200_000).ratio).toBe(1);
    expect(contextUsage(150_000, 200_000).title).toBe("150,000 of 200,000 tokens (75%) used by the last agent turn");
  });

  it("shows the count alone when the window is unknown", () => {
    expect(contextUsage(1234, null)).toMatchObject({ label: "1.2k", ratio: null, level: "ok" });
    expect(contextUsage(1234, 0).ratio).toBeNull();
  });

  it("shows an empty bar before the first agent turn", () => {
    expect(contextUsage(null, 8192)).toMatchObject({ label: "", ratio: 0 });
    expect(contextUsage(null, undefined)).toMatchObject({ label: "", ratio: null, title: "No agent turn yet" });
  });
});

describe("agentModelInfo", () => {
  const models = [
    { id: "m1", display_name: "Claude Opus 5.5", model_name: "claude-opus-5-5", context_window: 200000, thinking_levels: ["low", "medium", "high"], default_thinking_level: "medium" },
    { id: "m2", display_name: "", model_name: "tiny", context_window: 0 },
  ] as unknown as AIModel[];

  it("uses the visible model's name and window", () => {
    expect(agentModelInfo(models, { ai_model_id: "m1" })).toEqual({ label: "Claude Opus 5.5", contextWindow: 200000, thinkingLevels: ["low", "medium", "high"], defaultThinkingLevel: "medium" });
    expect(agentModelInfo(models, { ai_model_id: "m2" })).toEqual({ label: "tiny", contextWindow: null, thinkingLevels: [], defaultThinkingLevel: null });
  });

  it("falls back to the agent's model name, then to plain words, never the id", () => {
    expect(agentModelInfo(models, { ai_model_id: "gone", model: "GPT-6.1" })).toEqual({ label: "GPT-6.1", contextWindow: null, thinkingLevels: [], defaultThinkingLevel: null });
    expect(agentModelInfo(null, { ai_model_id: "gone" }).label).toBe("Model unavailable");
    expect(agentModelInfo(models, {}).label).toBe("No model set");
    expect(agentModelInfo(models, undefined).label).toBe("No model set");
  });
});

describe("browserIndicator", () => {
  it("labels each state and carries the failure reason", () => {
    expect(browserIndicator({ state: "online" })).toEqual({
      state: "online",
      online: true,
      label: "Browser online",
      title: "Browser online: dedicated browser pod ready",
    });
    expect(browserIndicator({ state: "error", reason: "image" })?.title).toBe("Browser error: browser image cannot be pulled");
    expect(browserIndicator({ state: "starting" })).toMatchObject({ label: "Browser starting", online: false });
  });

  it("hides when there is no browser", () => {
    expect(browserIndicator(undefined)).toBeNull();
    expect(browserIndicator(null)).toBeNull();
    expect(browserIndicator({ state: "none" })).toBeNull();
  });
});

describe("side panel width", () => {
  it("keeps the panel at least 320px and the chat at least 380px", async () => {
    const { clampSideWidth } = await import("./agentView");
    expect(clampSideWidth(100, 1200)).toBe(320);
    expect(clampSideWidth(500.4, 1200)).toBe(500);
    expect(clampSideWidth(1000, 1200)).toBe(820);
    // A container too narrow for both still gives the panel its minimum.
    expect(clampSideWidth(600, 500)).toBe(320);
  });

  it("reads a remembered width, falling back to 480", async () => {
    const { storedSideWidth } = await import("./agentView");
    expect(storedSideWidth("560")).toBe(560);
    expect(storedSideWidth(null)).toBe(480);
    expect(storedSideWidth("junk")).toBe(480);
    expect(storedSideWidth("100")).toBe(480);
  });
});
