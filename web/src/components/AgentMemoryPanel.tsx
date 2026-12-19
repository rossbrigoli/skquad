"use client";

// S-355: agent "Memory" tab. S-444 reworks it on the UI v3 design system:
//
//   Summary — what the agent remembers, by where it came from (tasks,
//             chats, imported).
//   Toolbar — search (content and tags), a source filter, Refresh, and
//             "Add memories", which opens the import dialog.
//   List    — one row per memory (S-474): where it came from, a one-line
//             preview, when, "Show more" (the full text, tags, the task it
//             came from, trust) and Delete. "Show older memories" at the
//             end reads further back (the API caps a read at 200).
//
// The import (S-309 endpoint, owner only) is unchanged: paste entries
// separated by blank lines, or load a .txt/.md/.json file. The batch id
// comes from the file name, so retrying a failed import is idempotent.
//
// S-447: no review states in the UI (a memory is a memory). Delete makes
// the agent forget one memory; the owner or a platform admin can do it,
// and the server audits it with the memory's text, the user and the time.
//
// S-461: "Tidy up memory" (MemoryTidyUp) sits under the summary. Merged
// entries from an applied tidy-up show as "From a tidy-up".

import { useMemo, useRef, useState, type ReactNode } from "react";
import Link from "next/link";
import { apiPost, ApiError } from "../lib/api";
import { useAuth } from "../lib/auth";
import { formatRelativeTime, orText, plural } from "../lib/format";
import { useApi } from "../lib/useApi";
import {
  buildMemoryListPath,
  countMemories,
  deleteAgentMemory,
  entryTags,
  filterMemories,
  makeBatchId,
  MEMORY_LIST_CAP,
  MEMORY_PAGE,
  MEMORY_SOURCE_LABELS,
  memorySource,
  parseMemoryFile,
  splitMemoryText,
  summarizeImportResult,
  validateImportBatch,
  type AgentMemoryEntry,
  type MemoryImportItem,
  type MemoryImportResult,
  type MemoryCounts,
  type MemoryListResponse,
  type MemorySourceFilter,
} from "../lib/agentMemory";
import { ConfirmDialog } from "./ConfirmDialog";
import { EmptyState } from "./EmptyState";
import { Loading } from "./Loading";
import { Modal } from "./Modal";
import { IconSearch, IconTrash } from "./icons";
import { MemoryTidyUp } from "./MemoryTidyUp";
import { stripStatusMarker } from "../lib/chat";

const SOURCE_FILTERS: { id: MemorySourceFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "task", label: "Tasks" },
  { id: "chat", label: "Chats" },
  { id: "import", label: "Imported" },
  { id: "tidied", label: "Tidied" },
];

// memoryExcerpt shortens a memory for a label or the delete confirm.
function memoryExcerpt(content: string, max: number): string {
  const flat = content.replaceAll(/\s+/g, " ").trim();
  return flat.length > max ? `${flat.slice(0, max).trimEnd()}…` : flat;
}

function absoluteTime(value?: string): string {
  if (!value) return "";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? value : parsed.toLocaleString();
}

// MemoryRow (S-474): one memory as a list row. Closed, it is one line:
// where it came from, a one-line preview, up to two tags, when, Show more
// and Delete. Show more opens the row to the full text with its tags, the
// task it came from and its trust level.
function MemoryRow({ entry, onDelete }: { readonly entry: AgentMemoryEntry; readonly onDelete: () => void }) {
  const [open, setOpen] = useState(false);
  // "migrated" is the tag every import gets; it says nothing to the owner.
  const tags = entryTags(entry).filter((tag) => tag !== "migrated");
  const source = memorySource(entry);
  // S-474: a task memory can end with the runtime's status marker line.
  const content = stripStatusMarker(entry.content);
  const bodyId = `memory-body-${entry.id}`;
  return (
    <article className={`memory-row memory-${source}${open ? " is-open" : ""}`} data-testid="memory-entry">
      <div className="memory-row-line">
        <span className="memory-source">{MEMORY_SOURCE_LABELS[source]}</span>
        <span className="memory-preview" title={open ? undefined : memoryExcerpt(content, 300)}>
          {open ? "" : memoryExcerpt(content, 400)}
        </span>
        {!open && tags.length > 0 ? (
          <span className="memory-row-tags">
            {tags.slice(0, 2).map((tag) => (
              <span key={tag} className="memory-tag">
                #{tag}
              </span>
            ))}
          </span>
        ) : null}
        <time className="memory-time" dateTime={entry.created_at} title={absoluteTime(entry.created_at)}>
          {formatRelativeTime(entry.created_at)}
        </time>
        <button
          type="button"
          className="memory-more"
          onClick={() => setOpen((o) => !o)}
          aria-expanded={open}
          aria-controls={bodyId}
        >
          {open ? "Show less" : "Show more"}
        </button>
        <button
          type="button"
          className="btn btn-ghost btn-sm memory-delete"
          onClick={onDelete}
          aria-label={`Delete memory: ${memoryExcerpt(content, 60)}`}
          title="Delete this memory"
        >
          <IconTrash size={14} />
        </button>
      </div>
      {open ? (
        <div className="memory-row-body" id={bodyId}>
          <p className="memory-content">{content}</p>
          <footer className="memory-card-foot">
            {tags.map((tag) => (
              <span key={tag} className="memory-tag">
                #{tag}
              </span>
            ))}
            {entry.source_task_id && entry.squad_id ? (
              <Link className="memory-task-link" href={`/squads/${entry.squad_id}/tasks/${entry.source_task_id}`}>
                Open the task
              </Link>
            ) : null}
            <span className="memory-trust" title="How far the agent trusts this memory">
              trust: {entry.trust_level.replaceAll("_", " ")}
            </span>
          </footer>
        </div>
      ) : null}
    </article>
  );
}

function MemorySummary({ entries, capped }: { readonly entries: readonly AgentMemoryEntry[]; readonly capped: boolean }) {
  const counts = countMemories(entries);
  const items: [string, number][] = [
    ["From tasks", counts.task],
    ["From chats", counts.chat],
    ["Imported", counts.import],
  ];
  return (
    <div className="memory-summary" aria-label="Memory summary">
      <div className="memory-stat memory-stat-main">
        <span className="memory-stat-value">
          {counts.all}
          {capped ? "+" : ""}
        </span>
        <span className="memory-stat-label">{counts.all === 1 ? "memory" : "memories"}</span>
      </div>
      {items.map(([label, value]) => (
        <div key={label} className="memory-stat">
          <span className="memory-stat-value">{value}</span>
          <span className="memory-stat-label">{label}</span>
        </div>
      ))}
    </div>
  );
}

// The import outcome: an alert when it failed, a polite status otherwise.
function ImportMessage({ message, isError }: { readonly message: string; readonly isError: boolean }) {
  if (!message) return null;
  if (isError) {
    return (
      <p className="notice error" role="alert">
        {message}
      </p>
    );
  }
  return <output className="notice success memory-import-done">{message}</output>;
}

// emptyMemoryHint: the empty state's hint. The "give it facts" line shows
// only to someone who can add memories (S-455).
export function emptyMemoryHint(canAdd: boolean): string {
  const base = "The agent saves what it learns when it finishes a task, and keeps a summary when a chat is reset.";
  return canAdd ? `${base} You can also give it facts to remember now.` : base;
}

// DeleteMemoryDialog confirms and deletes one memory (S-447); it renders
// nothing while no entry is picked. A failed delete keeps the dialog open
// with the error.
function DeleteMemoryDialog({
  agentId,
  token,
  entry,
  onClose,
  onDeleted,
}: {
  readonly agentId: string;
  readonly token: string;
  readonly entry: AgentMemoryEntry | null;
  readonly onClose: () => void;
  readonly onDeleted: () => void;
}) {
  if (!entry) return null;
  return (
    <ConfirmDialog
      title="Delete this memory?"
      body="The agent forgets it straight away. This cannot be undone. The audit log keeps the text, who deleted it and when."
      onClose={onClose}
      onConfirm={async () => {
        try {
          await deleteAgentMemory(agentId, entry.id, token);
        } catch (err) {
          throw new Error(err instanceof ApiError ? `Delete failed: ${err.message}` : "Delete failed.");
        }
        onDeleted();
      }}
    >
      <blockquote className="memory-delete-quote">{memoryExcerpt(stripStatusMarker(entry.content), 600)}</blockquote>
    </ConfirmDialog>
  );
}

function ImportDialog({
  agentId,
  token,
  onClose,
  onImported,
}: {
  readonly agentId: string;
  readonly token: string;
  readonly onClose: () => void;
  readonly onImported: (summary: string) => void;
}) {
  const [draft, setDraft] = useState("");
  const [items, setItems] = useState<MemoryImportItem[]>([]);
  const [sourceName, setSourceName] = useState("");
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [isError, setIsError] = useState(false);
  const fileRef = useRef<HTMLInputElement>(null);

  const effectiveItems: MemoryImportItem[] =
    items.length > 0 ? items : splitMemoryText(draft).map((content) => ({ content, tags: ["migrated"] }));
  const validationError = validateImportBatch(effectiveItems);
  const batchId = makeBatchId(orText(sourceName, "manual"));

  async function onFile(file: File) {
    setIsError(false);
    try {
      const text = await file.text();
      const parsed = parseMemoryFile(file.name, text);
      if (parsed.error) {
        setIsError(true);
        setMessage(`${file.name}: ${parsed.error}`);
        return;
      }
      setItems(parsed.items);
      setSourceName(file.name.replace(/\.[a-z0-9]+$/i, ""));
      setDraft("");
      setMessage(`Loaded ${plural(parsed.items.length, "item")} from ${file.name}.`);
    } catch {
      setIsError(true);
      setMessage(`Could not read ${file.name}.`);
    }
  }

  async function importBatch() {
    if (validationError) {
      setIsError(true);
      setMessage(validationError);
      return;
    }
    setBusy(true);
    setIsError(false);
    setMessage("");
    try {
      const result = await apiPost<MemoryImportResult>(`/agents/${agentId}/memory/import`, token, {
        batch_id: batchId,
        items: effectiveItems.map((item) => ({ content: item.content.trim(), tags: item.tags })),
      });
      onImported(summarizeImportResult(result));
    } catch (err) {
      setIsError(true);
      setMessage(err instanceof ApiError ? `Import failed: ${err.message}` : "Import failed.");
      setBusy(false);
    }
  }

  const itemNoun = effectiveItems.length === 1 ? "memory" : "memories";
  const footer = (
    <>
      <button type="button" className="btn" onClick={onClose} disabled={busy}>
        Cancel
      </button>
      <button
        type="button"
        className="btn btn-primary"
        disabled={busy || validationError !== ""}
        onClick={() => void importBatch()}
      >
        {busy ? <Loading>Adding…</Loading> : `Add ${effectiveItems.length} ${itemNoun}`}
      </button>
    </>
  );

  return (
    <Modal title="Add memories" onClose={onClose} footer={footer}>
      <p className="field-hint">
        Write one memory per paragraph: a blank line starts the next one. They are stored as trusted, so the agent can
        recall them straight away. Up to 100 at a time, 4,000 characters each.
      </p>
      <label className="field">
        <span>Memories</span>
        <textarea
          aria-label="Memory entries to import"
          rows={9}
          value={draft}
          placeholder={"The user prefers UTC timestamps.\n\nThe project deploys through ArgoCD, never kubectl apply."}
          onChange={(e) => {
            setDraft(e.target.value);
            setItems([]);
            setSourceName("");
            setMessage("");
          }}
        />
      </label>
      <div className="memory-import-file">
        <button type="button" className="btn btn-sm" onClick={() => fileRef.current?.click()}>
          Load a file
        </button>
        <span className="field-hint">.txt, .md, or .json (a list of strings, or {"{\"items\": [...]}"})</span>
        <input
          ref={fileRef}
          type="file"
          aria-label="Memory file"
          accept=".txt,.md,.json,text/plain,application/json"
          style={{ display: "none" }}
          onChange={(e) => {
            const file = e.target.files?.[0];
            e.target.value = "";
            if (file) void onFile(file);
          }}
        />
      </div>
      {validationError !== "" && items.length === 0 && draft.trim() !== "" ? (
        <p className="field-hint memory-import-hint">{validationError}</p>
      ) : null}
      <ImportMessage message={message} isError={isError} />
    </Modal>
  );
}

// MemoryToolbar: search, the source filter with its counts, Refresh and
// Add memories.
function MemoryToolbar({
  query,
  onQuery,
  source,
  onSource,
  counts,
  onRefresh,
  addButton,
}: {
  readonly query: string;
  readonly onQuery: (q: string) => void;
  readonly source: MemorySourceFilter;
  readonly onSource: (s: MemorySourceFilter) => void;
  readonly counts: MemoryCounts;
  readonly onRefresh: () => void;
  readonly addButton: ReactNode;
}) {
  return (
    <div className="directory-toolbar memory-toolbar">
      <label className="directory-search">
        <span className="sr-only">Search memories</span>
        <IconSearch />
        <input type="search" value={query} onChange={(e) => onQuery(e.target.value)} placeholder="Search memories and tags" />
      </label>
      <fieldset className="segmented" aria-label="Where it came from">
        {SOURCE_FILTERS.filter((s) => s.id !== "tidied" || counts.tidied > 0 || source === "tidied").map((s) => (
          <button
            key={s.id}
            type="button"
            className={source === s.id ? "segmented-btn active" : "segmented-btn"}
            aria-pressed={source === s.id}
            onClick={() => onSource(s.id)}
          >
            {s.label} <span className="mono">{counts[s.id]}</span>
          </button>
        ))}
      </fieldset>
      <span className="memory-toolbar-end">
        <button type="button" className="btn btn-ghost" onClick={onRefresh}>
          Refresh
        </button>
        {addButton}
      </span>
    </div>
  );
}

// MemoryResults: the filtered cards, or a no-match note with Clear filters.
function MemoryResults({
  shown,
  filtered,
  onClear,
  onDelete,
}: {
  readonly shown: readonly AgentMemoryEntry[];
  readonly filtered: boolean;
  readonly onClear: () => void;
  readonly onDelete: (entry: AgentMemoryEntry) => void;
}) {
  if (shown.length === 0) {
    return (
      <div className="memory-no-match">
        <p>No memory matches {filtered ? "these filters" : "yet"}.</p>
        <button type="button" className="btn btn-sm" onClick={onClear}>
          Clear filters
        </button>
      </div>
    );
  }
  return (
    <div className="memory-list">
      {shown.map((entry) => (
        <MemoryRow key={entry.id} entry={entry} onDelete={() => onDelete(entry)} />
      ))}
    </div>
  );
}

export function AgentMemoryPanel({
  agentId,
  canAdd = true,
}: {
  readonly agentId: string;
  // S-455: importing is squad-owner only; an admin viewing someone
  // else's agent reads the memories without the Add button.
  readonly canAdd?: boolean;
}) {
  const { token, mode } = useAuth();
  const [limit, setLimit] = useState(MEMORY_PAGE);
  const list = useApi<MemoryListResponse>(buildMemoryListPath(agentId, limit));
  const authedToken = mode === "oidc" ? "" : token;

  const [query, setQuery] = useState("");
  const [source, setSource] = useState<MemorySourceFilter>("all");
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState<AgentMemoryEntry | null>(null);
  const [note, setNote] = useState("");

  const entries = useMemo(() => list.data?.memories ?? [], [list.data]);
  const counts = countMemories(entries);
  const shown = useMemo(() => filterMemories(entries, { query, source }), [entries, query, source]);
  // A full page means there may be older memories to read.
  const more = entries.length >= limit && limit < MEMORY_LIST_CAP;
  const filtered = query.trim() !== "" || source !== "all";

  const addButton = canAdd ? (
    <button type="button" className="btn btn-primary" onClick={() => setAdding(true)}>
      Add memories
    </button>
  ) : null;

  let body;
  if (list.error) {
    body = <div className="notice error">Memory unavailable: {list.error}</div>;
  } else if (list.loading && list.data === null) {
    body = <p className="field-hint"><Loading>Loading memory…</Loading></p>;
  } else if (entries.length === 0) {
    body = (
      <div className="memory-empty">
        <EmptyState
          title="Nothing remembered yet"
          hint={emptyMemoryHint(canAdd)}
        />
        {addButton}
      </div>
    );
  } else {
    body = (
      <>
        <MemorySummary entries={entries} capped={more} />
        <MemoryTidyUp
          agentId={agentId}
          token={authedToken}
          supported={list.data?.compaction_supported === true}
          memoryCount={entries.length}
          onApplied={(summary) => {
            setNote(summary);
            list.refresh();
          }}
        />
        <MemoryToolbar
          query={query}
          onQuery={setQuery}
          source={source}
          onSource={setSource}
          counts={counts}
          onRefresh={() => list.refresh()}
          addButton={addButton}
        />
        <MemoryResults
          shown={shown}
          filtered={filtered}
          onClear={() => {
            setQuery("");
            setSource("all");
          }}
          onDelete={(entry) => {
            setNote("");
            setDeleting(entry);
          }}
        />
        {more ? (
          <div className="memory-more-row">
            <button
              type="button"
              className="btn"
              disabled={list.loading}
              onClick={() => setLimit((l) => Math.min(l + MEMORY_PAGE, MEMORY_LIST_CAP))}
            >
              {list.loading ? <Loading>Loading…</Loading> : "Show older memories"}
            </button>
          </div>
        ) : null}
      </>
    );
  }

  return (
    <section className="memory-panel" aria-label="Agent memory">
      {note ? (
        <output className="notice success" aria-live="polite">
          {note}
        </output>
      ) : null}
      {body}
      <DeleteMemoryDialog
        agentId={agentId}
        token={authedToken}
        entry={deleting}
        onClose={() => setDeleting(null)}
        onDeleted={() => {
          setDeleting(null);
          setNote("Memory deleted. The agent no longer remembers it.");
          list.refresh();
        }}
      />
      {adding ? (
        <ImportDialog
          agentId={agentId}
          token={authedToken}
          onClose={() => setAdding(false)}
          onImported={(summary) => {
            setAdding(false);
            setNote(summary);
            list.refresh();
          }}
        />
      ) : null}
    </section>
  );
}
