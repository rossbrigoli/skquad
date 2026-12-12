import { describe, expect, it } from "vitest";
import type { AgentBrowser } from "./api";
import { browserChip } from "./browserState";

describe("browserChip (S-375)", () => {
  it("renders nothing when the field is absent or the agent has no browser", () => {
    expect(browserChip(undefined)).toBeNull();
    expect(browserChip(null)).toBeNull();
    expect(browserChip({ state: "none" })).toBeNull();
    expect(browserChip({ state: "weird" } as unknown as AgentBrowser)).toBeNull();
  });

  it("maps each state to a chip", () => {
    expect(browserChip({ state: "online" })).toEqual({
      label: "Online",
      chipClass: "chip-done",
      detail: "dedicated browser pod ready",
    });
    expect(browserChip({ state: "starting" })).toMatchObject({ label: "Starting", chipClass: "chip-pending", detail: "browser pod starting" });
    expect(browserChip({ state: "asleep" })).toMatchObject({ label: "Asleep", chipClass: "chip-idle" });
    expect(browserChip({ state: "error" })).toMatchObject({ label: "Error", chipClass: "chip-error", detail: "browser pod failed" });
  });

  it("explains reasons, and never echoes an unknown one", () => {
    expect(browserChip({ state: "error", reason: "quota" })?.detail).toBe("browser pod limit reached");
    expect(browserChip({ state: "error", reason: "image" })?.detail).toBe("browser image cannot be pulled");
    expect(browserChip({ state: "error", reason: "crashloop" })?.detail).toBe("browser keeps crashing");
    expect(browserChip({ state: "error", reason: "config" })?.detail).toBe("browser not configured on the platform");
    expect(browserChip({ state: "starting", reason: "unknown" })?.detail).toBe("status not confirmed yet");
    expect(browserChip({ state: "error", reason: "unknown" })?.detail).toBe("browser pod failed");
    const odd = { state: "error", reason: "used: pods=10" } as unknown as AgentBrowser;
    expect(browserChip(odd)?.detail).toBe("browser pod failed");
    const oddStarting = { state: "starting", reason: "toString" } as unknown as AgentBrowser;
    expect(browserChip(oddStarting)?.detail).toBe("browser pod starting");
  });
});
