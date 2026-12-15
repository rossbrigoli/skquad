import { describe, expect, it } from "vitest";
import { ApiError } from "./api";
import {
  belowFloor,
  commandsFromText,
  commandsToText,
  execSettingsErrorText,
  execSettingsSummary,
  parseExecSettingsView,
  warningText,
} from "./execSettings";

describe("parseExecSettingsView", () => {
  it("reads the API view", () => {
    const v = parseExecSettingsView({
      agent_id: "a1",
      tier: "medium",
      allowed_commands: ["git status", 7],
      min_tier: "medium",
      effective_tier: "medium",
      exec_granted: true,
      warnings: ["w"],
      etag: "e1",
    });
    expect(v).toEqual({
      tier: "medium",
      allowedCommands: ["git status"],
      minTier: "medium",
      effectiveTier: "medium",
      execGranted: true,
      warnings: ["w"],
      etag: "e1",
    });
  });

  it("falls back safely on odd input", () => {
    const v = parseExecSettingsView({ tier: "root", min_tier: "x" });
    expect(v.tier).toBe("low");
    expect(v.minTier).toBe("");
    expect(v.effectiveTier).toBe("low");
    expect(v.execGranted).toBe(false);
    expect(parseExecSettingsView(null).allowedCommands).toEqual([]);
  });
});

describe("commands text", () => {
  it("one per line, spaces collapsed, blanks dropped", () => {
    expect(commandsFromText("  git   status \n\n go test *\n")).toEqual(["git status", "go test *"]);
    expect(commandsToText(["a", "b c"])).toBe("a\nb c");
    expect(commandsFromText("")).toEqual([]);
  });
});

describe("belowFloor", () => {
  it("compares tiers to the platform minimum", () => {
    expect(belowFloor("low", "")).toBe(false);
    expect(belowFloor("low", "medium")).toBe(true);
    expect(belowFloor("medium", "medium")).toBe(false);
    expect(belowFloor("medium", "high")).toBe(true);
    expect(belowFloor("high", "medium")).toBe(false);
  });
});

describe("warningText", () => {
  it("rewords the control plane's known warnings", () => {
    expect(warningText("allowed_commands is empty: at tier medium every command is refused")).toMatch(/every command is refused/);
    expect(warningText("allowed_commands is empty: at tier high every command needs the owner's approval")).toMatch(/waits for your approval/);
    expect(warningText("allowed_commands has no effect at tier low: every command not denied by the platform runs")).toMatch(/no effect at Low/);
    expect(warningText('allowed command "python *" runs code from its arguments: it lets the agent run anything')).toBe(
      '"python *" runs code from its arguments: it lets the agent run anything.',
    );
    expect(warningText("something new")).toBe("something new");
  });
});

describe("execSettingsSummary", () => {
  const base = parseExecSettingsView({ tier: "medium", effective_tier: "medium", allowed_commands: ["a"], exec_granted: true });
  it("names the tier, the list size and a missing grant", () => {
    expect(execSettingsSummary(base, "")).toBe("Medium · 1 command");
    expect(execSettingsSummary({ ...base, allowedCommands: ["a", "b"], execGranted: false }, "")).toBe(
      "Medium · 2 commands · exec not granted",
    );
    expect(execSettingsSummary({ ...base, effectiveTier: "low" }, "")).toBe("Low");
    expect(execSettingsSummary(null, "boom")).toBe("Could not load");
    expect(execSettingsSummary(null, "")).toBe("");
  });
});

describe("execSettingsErrorText", () => {
  it("explains each refusal", () => {
    expect(execSettingsErrorText(new ApiError(400, "bad command"))).toBe("Not saved: bad command.");
    expect(execSettingsErrorText(new ApiError(403, "x"))).toMatch(/Only the squad owner/);
    expect(execSettingsErrorText(new ApiError(412, "x"))).toMatch(/your edits were kept/);
    expect(execSettingsErrorText(new ApiError(428, "x"))).toMatch(/version/);
    expect(execSettingsErrorText(new Error("offline"))).toBe("Not saved: offline.");
  });
});
