// S-464: the empty-state hint, split out of AgentMemoryPanel (Sonar S3776).
import { describe, expect, it } from "vitest";
import { emptyMemoryHint } from "./AgentMemoryPanel";

describe("emptyMemoryHint", () => {
  it("adds the 'give it facts' line only for someone who can add memories", () => {
    const base = "The agent saves what it learns when it finishes a task, and keeps a summary when a chat is reset.";
    expect(emptyMemoryHint(true)).toBe(`${base} You can also give it facts to remember now.`);
    expect(emptyMemoryHint(false)).toBe(base);
  });
});
