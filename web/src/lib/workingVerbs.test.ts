import { describe, expect, it } from "vitest";
import { WORKING_VERBS, pickWorkingVerb } from "./workingVerbs";

describe("pickWorkingVerb", () => {
  it("maps the random number onto the list", () => {
    expect(pickWorkingVerb(() => 0)).toBe(WORKING_VERBS[0]);
    expect(pickWorkingVerb(() => 0.999999)).toBe(WORKING_VERBS.at(-1));
  });

  it("stays inside the list for out-of-range numbers", () => {
    expect(pickWorkingVerb(() => 1)).toBe(WORKING_VERBS.at(-1));
    expect(pickWorkingVerb(() => -0.5)).toBe(WORKING_VERBS[0]);
  });

  it("uses Math.random by default", () => {
    expect(WORKING_VERBS).toContain(pickWorkingVerb());
  });

  it("lists distinct -ing words", () => {
    expect(new Set(WORKING_VERBS).size).toBe(WORKING_VERBS.length);
    for (const verb of WORKING_VERBS) expect(verb).toMatch(/^[A-Z][a-z]+ing$/);
  });
});
