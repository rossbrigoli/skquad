import { describe, expect, it } from "vitest";
import { pickActiveSection } from "./settingsNav";

const tops = (...t: number[]) => t.map((top, i) => ({ id: `s${i}`, top }));

describe("pickActiveSection", () => {
  it("is the first section before any has scrolled past the line", () => {
    expect(pickActiveSection(tops(200, 900, 1600), false)).toBe("s0");
  });
  it("is the last section whose top is past the line", () => {
    expect(pickActiveSection(tops(-800, 100, 700), false)).toBe("s1");
  });
  it("is the last section at the bottom of the page", () => {
    expect(pickActiveSection(tops(-800, -100, 500), true)).toBe("s2");
  });
  it("is empty with no sections", () => {
    expect(pickActiveSection([], false)).toBe("");
  });
});
