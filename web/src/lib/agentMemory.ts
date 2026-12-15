// S-355: agent memory client logic (Memory tab on the agent page).
//
// Pure, browser-independent helpers for:
//   GET  /api/v1/agents/{id}/memory?limit=N   owner | platform_admin
//   POST /api/v1/agents/{id}/memory/import    owner only
//   DELETE /api/v1/agents/{id}/memory/{entry} owner | platform_admin (S-447)
//
// Import contract (S-309): {"batch_id": "...", "items": [{"content",
// "tags"}]} → {"batch_id", "imported", "skipped", "failed"}. Max 100
// items per batch, 4000 characters per item; the server validates
// fail-fast, but the UI pre-validates to give instant feedback.
//
// Entry labels mirror the real write paths: provenance "chat_reset"
// (chat reset archives the transcript), "task_completion" (agent
// persist_memory), "migrated" (owner import, trusted_user/approved) and
// "compact" (a merged entry from an applied tidy-up, S-461).

import { apiDelete, type ApiState } from "./api";

export type AgentMemoryEntry = {
  id: string;
  agent_id: string;
  squad_id?: string;
  content: string;
  raw_content?: string;
  trust_level: string;
  provenance: string;
  review_status: string;
  source_task_id?: string;
  metadata?: Record<string, unknown>;
  created_at: string;
};

// compaction_supported (S-461): the control plane offers memory tidy-up.
export type MemoryListResponse = { memories: AgentMemoryEntry[]; compaction_supported?: boolean };

export type MemoryImportItem = { content: string; tags?: string[] };

export type MemoryImportResult = {
  batch_id: string;
  imported: number;
  skipped: number;
  failed: number;
};

export type MemoryPanelState = ApiState<MemoryListResponse>;

export const MEMORY_IMPORT_MAX_ITEMS = 100;
export const MEMORY_ITEM_MAX_CHARS = 4000;

// countChars counts code points, matching the server's utf8 rune count.
export function countChars(value: string): number {
  return [...value].length;
}

// splitMemoryText turns pasted/file text into candidate entries on
// blank-line boundaries (single newlines stay inside one entry, so
// multi-line memories survive intact).
export function splitMemoryText(text: string): string[] {
  return text
    .split(/\n\s*\n/)
    .map((chunk) => chunk.trim())
    .filter((chunk) => chunk !== "");
}

// parseMemoryFile interprets an uploaded file. .json accepts either a
// string array or {"items": [{"content", "tags"} | "str"]}; everything
// else is treated as plain text and split on blank lines.
export function parseMemoryFile(
  filename: string,
  text: string,
): { items: MemoryImportItem[]; error?: string } {
  if (filename.toLowerCase().endsWith(".json")) {
    try {
      const parsed = JSON.parse(text) as unknown;
      const rawItems = Array.isArray(parsed)
        ? parsed
        : (parsed as { items?: unknown })?.items;
      if (!Array.isArray(rawItems)) {
        return { items: [], error: "JSON must be an array of strings or {\"items\": [...]}." };
      }
      const items: MemoryImportItem[] = [];
      for (const raw of rawItems) {
        if (typeof raw === "string") {
          items.push({ content: raw.trim(), tags: ["migrated"] });
        } else if (raw && typeof raw === "object" && typeof (raw as MemoryImportItem).content === "string") {
          const item = raw as MemoryImportItem;
          items.push({ content: item.content.trim(), tags: item.tags ?? ["migrated"] });
        } else {
          return { items: [], error: `Invalid item at index ${items.length}: expected a string or {content, tags}.` };
        }
      }
      return { items };
    } catch {
      return { items: [], error: "Could not parse JSON file." };
    }
  }
  return { items: splitMemoryText(text).map((content) => ({ content, tags: ["migrated"] })) };
}

// validateImportBatch mirrors the server's fail-fast rules so the
// button can explain problems before a round-trip. Returns "" when ok.
export function validateImportBatch(items: MemoryImportItem[]): string {
  if (items.length === 0) return "Add at least one memory item.";
  if (items.length > MEMORY_IMPORT_MAX_ITEMS) {
    return `A batch may contain at most ${MEMORY_IMPORT_MAX_ITEMS} items (got ${items.length}).`;
  }
  for (let i = 0; i < items.length; i += 1) {
    const content = items[i].content.trim();
    if (content === "") return `Item ${i + 1}: content is required.`;
    if (countChars(content) > MEMORY_ITEM_MAX_CHARS) {
      return `Item ${i + 1}: content exceeds ${MEMORY_ITEM_MAX_CHARS} characters.`;
    }
  }
  return "";
}

// trimDashes drops leading and trailing "-" in one linear pass (a
// /(-+$)/ regex backtracks quadratically on long runs of dashes).
function trimDashes(s: string): string {
  let start = 0;
  let end = s.length;
  while (start < end && s[start] === "-") start += 1;
  while (end > start && s[end - 1] === "-") end -= 1;
  return s.slice(start, end);
}

// makeBatchId builds a retry-stable batch id: the same seed within one
// panel session yields the same id, so re-sending a failed import is
// idempotent server-side (rows key on agent+batch+content hash).
export function makeBatchId(seed: string): string {
  const clean = trimDashes(seed.trim().toLowerCase().replace(/[^a-z0-9_-]+/g, "-"));
  return clean === "" ? `memory-${Date.now()}` : `memory-${clean}`;
}

// summarizeImportResult renders the one-line feedback after an import.
export function summarizeImportResult(result: MemoryImportResult): string {
  return `Batch ${result.batch_id}: ${result.imported} imported · ${result.skipped} skipped (already present) · ${result.failed} failed`;
}

// provenanceLabel labels each entry by how it actually got there.
export function provenanceLabel(entry: AgentMemoryEntry): string {
  switch (entry.provenance) {
    case "chat_reset":
      return "chat reset archive";
    case "task_completion":
      return "task completion";
    case "migrated":
      return "owner import";
    case "compact":
      return "tidy-up merge";
    default:
      return entry.provenance;
  }
}

// entryTags reads the metadata.tags array written by the import path.
export function entryTags(entry: AgentMemoryEntry): string[] {
  const tags = entry.metadata?.tags;
  if (!Array.isArray(tags)) return [];
  return tags.filter((tag): tag is string => typeof tag === "string");
}

// memoryIsEmpty drives the empty state.
export function memoryIsEmpty(state: { data: MemoryListResponse | null }): boolean {
  return state.data === null || state.data.memories.length === 0;
}

// buildMemoryListPath builds the GET path with the panel's default cap.
export function buildMemoryListPath(agentId: string, limit = 100): string {
  return `/agents/${agentId}/memory?limit=${limit}`;
}

// S-444: the Memory tab's filters and summary.
export type MemorySource = "task" | "chat" | "import" | "tidied" | "other";
export type MemorySourceFilter = MemorySource | "all";

// memorySource buckets an entry by the write path that produced it.
export function memorySource(entry: AgentMemoryEntry): MemorySource {
  switch (entry.provenance) {
    case "task_completion":
      return "task";
    case "chat_reset":
      return "chat";
    case "migrated":
      return "import";
    case "compact":
      return "tidied";
    default:
      return "other";
  }
}

export const MEMORY_SOURCE_LABELS: Record<MemorySource, string> = {
  task: "From a task",
  chat: "From a chat",
  // S-455: neutral wording; the viewer may be an admin, not the importer.
  import: "Imported",
  tidied: "From a tidy-up",
  other: "Other",
};

export type MemoryCounts = Record<MemorySourceFilter, number>;

// countMemories feeds the summary chips and the filter counts.
export function countMemories(entries: readonly AgentMemoryEntry[]): MemoryCounts {
  const counts: MemoryCounts = { all: entries.length, task: 0, chat: 0, import: 0, tidied: 0, other: 0 };
  for (const entry of entries) {
    counts[memorySource(entry)] += 1;
  }
  return counts;
}

// filterMemories applies the search text (content and tags, case
// insensitive) and the source filter. S-447: there is no review filter;
// a memory is a memory.
export function filterMemories(
  entries: readonly AgentMemoryEntry[],
  filter: { readonly query: string; readonly source: MemorySourceFilter },
): AgentMemoryEntry[] {
  const needle = filter.query.trim().toLowerCase();
  return entries.filter((entry) => {
    if (filter.source !== "all" && memorySource(entry) !== filter.source) return false;
    if (needle === "") return true;
    if (entry.content.toLowerCase().includes(needle)) return true;
    return entryTags(entry).some((tag) => tag.toLowerCase().includes(needle));
  });
}

// MEMORY_PAGE is how many entries one "Show more" adds; the API caps a
// list at MEMORY_LIST_CAP.
export const MEMORY_PAGE = 50;
export const MEMORY_LIST_CAP = 200;

// deleteAgentMemory (S-447) makes the agent forget one memory. The
// server audits it with the memory's text, the user and the time.
export function deleteAgentMemory(agentId: string, memoryId: string, token: string): Promise<void> {
  return apiDelete(`/agents/${agentId}/memory/${encodeURIComponent(memoryId)}`, token);
}
