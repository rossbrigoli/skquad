import { afterEach, describe, expect, it } from "vitest";
import { agentFormInitials, hasDraftChanges, readAgentDraft, writeAgentDraft } from "./agentDraft";

describe("agent drafts", () => {
  const key = "skquad:agent-draft:user:squad";
  afterEach(() => sessionStorage.removeItem(key));

  it("persists a draft within the tab and clears it after creation or discard", () => {
    const blank = agentFormInitials();
    expect(hasDraftChanges(blank)).toBe(false);
    const draft = { ...blank, name: "reviewer", reportsToAgentId: "pm", storageEnabled: true };
    expect(hasDraftChanges(draft)).toBe(true);
    writeAgentDraft(key, draft);
    expect(readAgentDraft(key)).toEqual(draft);
    expect(readAgentDraft("skquad:agent-draft:other:squad")).toBeUndefined();
    writeAgentDraft(key);
    expect(readAgentDraft(key)).toBeUndefined();
  });

  it("retains an older draft without a manager", () => {
    const draft = { ...agentFormInitials(), name: "reviewer", systemPrompt: "Review releases" };
    sessionStorage.setItem(key, JSON.stringify({ ...draft, reportsToAgentId: undefined }));
    expect(readAgentDraft(key)).toEqual(draft);
  });

  it("ignores malformed and outdated drafts", () => {
    sessionStorage.setItem(key, "{");
    expect(readAgentDraft(key)).toBeUndefined();
    sessionStorage.setItem(key, JSON.stringify({ name: "missing other fields" }));
    expect(readAgentDraft(key)).toBeUndefined();
  });
});
