// S-355: unit tests for the agent-memory client helpers.

import { describe, expect, it } from "vitest";
import {
  buildMemoryListPath,
  countChars,
  entryTags,
  makeBatchId,
  memoryIsEmpty,
  parseMemoryFile,
  provenanceLabel,
  splitMemoryText,
  summarizeImportResult,
  validateImportBatch,
  MEMORY_IMPORT_MAX_ITEMS,
  MEMORY_ITEM_MAX_CHARS,
  type AgentMemoryEntry,
} from "./agentMemory";

function entry(overrides: Partial<AgentMemoryEntry> = {}): AgentMemoryEntry {
  return {
    id: "mem-1",
    agent_id: "ag-1",
    content: "The user prefers UTC timestamps",
    trust_level: "trusted_user",
    provenance: "migrated",
    review_status: "approved",
    created_at: "2026-12-11T00:00:00Z",
    ...overrides,
  };
}

describe("splitMemoryText", () => {
  it("splits on blank lines and keeps multi-line entries intact", () => {
    const text = "first memory\nstill first\n\nsecond memory\n\n\nthird";
    expect(splitMemoryText(text)).toEqual(["first memory\nstill first", "second memory", "third"]);
  });

  it("returns nothing for whitespace-only input", () => {
    expect(splitMemoryText("  \n\n \n")).toEqual([]);
  });
});

describe("parseMemoryFile", () => {
  it("treats .txt as blank-line separated entries", () => {
    const { items, error } = parseMemoryFile("notes.txt", "alpha\n\nbeta");
    expect(error).toBeUndefined();
    expect(items.map((i) => i.content)).toEqual(["alpha", "beta"]);
    expect(items[0].tags).toEqual(["migrated"]);
  });

  it("accepts a JSON array of strings", () => {
    const { items, error } = parseMemoryFile("m.json", '["one", "two"]');
    expect(error).toBeUndefined();
    expect(items.map((i) => i.content)).toEqual(["one", "two"]);
  });

  it("accepts {items:[{content,tags}]} and passes tags through", () => {
    const { items, error } = parseMemoryFile("m.json", '{"items":[{"content":"x","tags":["keep"]}]}');
    expect(error).toBeUndefined();
    expect(items).toEqual([{ content: "x", tags: ["keep"] }]);
  });

  it("rejects malformed JSON and wrong shapes with a message", () => {
    expect(parseMemoryFile("m.json", "{oops").error).toMatch(/parse/i);
    expect(parseMemoryFile("m.json", '{"nope":1}').error).toMatch(/array/i);
    expect(parseMemoryFile("m.json", '[123]').error).toMatch(/index 0/);
  });
});

describe("validateImportBatch", () => {
  it("requires at least one item", () => {
    expect(validateImportBatch([])).toMatch(/at least one/i);
  });

  it("bounds batch size at the server limit", () => {
    const items = Array.from({ length: MEMORY_IMPORT_MAX_ITEMS + 1 }, (_, i) => ({ content: `m${i}` }));
    expect(validateImportBatch(items)).toMatch(/at most 100/);
  });

  it("rejects empty and oversized contents with item numbers", () => {
    expect(validateImportBatch([{ content: "ok" }, { content: "  " }])).toMatch(/Item 2/);
    expect(validateImportBatch([{ content: "x".repeat(MEMORY_ITEM_MAX_CHARS + 1) }])).toMatch(/4000/);
    expect(validateImportBatch([{ content: "fine" }])).toBe("");
  });

  it("counts code points, not UTF-16 units", () => {
    const emoji = "🎉".repeat(MEMORY_ITEM_MAX_CHARS); // 4000 code points = 8000 UTF-16 units
    expect(countChars(emoji)).toBe(MEMORY_ITEM_MAX_CHARS);
    expect(validateImportBatch([{ content: emoji }])).toBe("");
  });
});

describe("makeBatchId", () => {
  it("normalizes a seed into a stable id", () => {
    expect(makeBatchId("My Notes.txt")).toBe("memory-my-notes-txt");
    expect(makeBatchId("My Notes.txt")).toBe(makeBatchId("my  notes.txt"));
  });

  it("falls back to a timestamp for empty seeds", () => {
    expect(makeBatchId("  ")).toMatch(/^memory-\d+$/);
  });

  it("trims leading and trailing dashes, keeps inner ones", () => {
    expect(makeBatchId("--a--b--")).toBe("memory-a--b");
    expect(makeBatchId("...notes!!")).toBe("memory-notes");
    expect(makeBatchId("----")).toMatch(/^memory-\d+$/);
  });

  it("stays linear on a long run of dashes (S-422, regex backtracking)", () => {
    const started = performance.now();
    expect(makeBatchId(`${"-".repeat(100_000)}x`)).toBe("memory-x");
    expect(performance.now() - started).toBeLessThan(1000);
  });
});

describe("labels", () => {
  it("summarizes an import result", () => {
    expect(summarizeImportResult({ batch_id: "b1", imported: 2, skipped: 1, failed: 0 })).toBe(
      "Batch b1: 2 imported · 1 skipped (already present) · 0 failed",
    );
  });

  it("labels each real provenance truthfully", () => {
    expect(provenanceLabel(entry({ provenance: "chat_reset" }))).toBe("chat reset archive");
    expect(provenanceLabel(entry({ provenance: "task_completion" }))).toBe("task completion");
    expect(provenanceLabel(entry({ provenance: "migrated" }))).toBe("owner import");
    expect(provenanceLabel(entry({ provenance: "future_thing" }))).toBe("future_thing");
  });

  it("reads tags from metadata and ignores junk", () => {
    expect(entryTags(entry({ metadata: { tags: ["migrated", 42] } }))).toEqual(["migrated"]);
    expect(entryTags(entry())).toEqual([]);
  });
});

describe("list helpers", () => {
  it("drives the empty state", () => {
    expect(memoryIsEmpty({ data: null })).toBe(true);
    expect(memoryIsEmpty({ data: { memories: [] } })).toBe(true);
    expect(memoryIsEmpty({ data: { memories: [entry()] } })).toBe(false);
  });

  it("builds the list path with a limit", () => {
    expect(buildMemoryListPath("ag-1")).toBe("/agents/ag-1/memory?limit=100");
    expect(buildMemoryListPath("ag-1", 5)).toBe("/agents/ag-1/memory?limit=5");
  });
});
