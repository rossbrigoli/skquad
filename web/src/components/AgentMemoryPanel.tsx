"use client";

// S-355: agent "Memory" tab. Two sections:
//
//   Import  — owner-only bulk write (S-309 endpoint). Paste text or
//             upload a .txt/.md/.json file; entries split on blank
//             lines (or JSON items). The batch id is derived from the
//             file/label so retrying a failed import is idempotent.
//   Entries — read-only list from GET /agents/{id}/memory (owner or
//             platform admin, S-355). Rows are labelled truthfully by
//             provenance: chat reset archives, task completions, and
//             owner imports, with trust/review badges.
//
// The list shows every stored row — including pending_review and
// rejected entries the agent's own semantic recall never returns —
// because the owner is the curator and needs to see what curation is
// pending.

import { useState } from "react";
import { apiPost, ApiError } from "../lib/api";
import { useAuth } from "../lib/auth";
import { orText, plural } from "../lib/format";
import { useApi } from "../lib/useApi";
import {
  buildMemoryListPath,
  entryTags,
  makeBatchId,
  memoryIsEmpty,
  parseMemoryFile,
  provenanceLabel,
  splitMemoryText,
  summarizeImportResult,
  validateImportBatch,
  type AgentMemoryEntry,
  type MemoryImportItem,
  type MemoryImportResult,
  type MemoryListResponse,
} from "../lib/agentMemory";

function formatTime(value?: string): string {
  if (!value) return "—";
  const parsed = new Date(value);
  return Number.isNaN(parsed.getTime()) ? value : parsed.toLocaleString();
}

function MemoryEntryRow({ entry }: { readonly entry: AgentMemoryEntry }) {
  const tags = entryTags(entry);
  return (
    <div className="memory-entry" data-testid="memory-entry">
      <div className="memory-entry-meta">
        <span className="metric-chip">{provenanceLabel(entry)}</span>
        <span className="metric-chip-sub">trust: {entry.trust_level}</span>
        <span className="metric-chip-sub">review: {entry.review_status}</span>
        {tags.map((tag) => (
          <span key={tag} className="inbox-flag">
            {tag}
          </span>
        ))}
        <span className="memory-entry-time">{formatTime(entry.created_at)}</span>
      </div>
      <div className="memory-entry-content">{entry.content}</div>
    </div>
  );
}

// The import outcome: an alert when it failed, a polite status otherwise.
function ImportMessage({ message, isError }: { readonly message: string; readonly isError: boolean }) {
  if (!message) return null;
  if (isError) {
    return (
      <p className="memory-message error" role="alert">
        {message}
      </p>
    );
  }
  return (
    <p className="memory-message">
      <output>{message}</output>
    </p>
  );
}

export function AgentMemoryPanel({ agentId }: { readonly agentId: string }) {
  const { token, mode } = useAuth();
  const list = useApi<MemoryListResponse>(buildMemoryListPath(agentId));
  const authedToken = mode === "oidc" ? "" : token;

  const [draft, setDraft] = useState("");
  const [items, setItems] = useState<MemoryImportItem[]>([]);
  const [sourceName, setSourceName] = useState("");
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [isError, setIsError] = useState(false);

  const effectiveItems: MemoryImportItem[] = items.length > 0
    ? items
    : splitMemoryText(draft).map((content) => ({ content, tags: ["migrated"] }));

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
      const result = await apiPost<MemoryImportResult>(`/agents/${agentId}/memory/import`, authedToken, {
        batch_id: batchId,
        items: effectiveItems.map((item) => ({ content: item.content.trim(), tags: item.tags })),
      });
      setMessage(summarizeImportResult(result));
      setDraft("");
      setItems([]);
      setSourceName("");
      list.refresh();
    } catch (err) {
      setIsError(true);
      setMessage(err instanceof ApiError ? `Import failed: ${err.message}` : "Import failed.");
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="memory-panel" style={{ marginTop: "var(--space-4, 16px)" }}>
      <section className="memory-section" aria-label="Import memory">
        <h3>Import memory</h3>
        <p className="field-hint">
          Paste entries (blank line between entries) or upload a .txt/.md/.json file. Each entry is
          stored as trusted, approved long-term memory — max 100 entries per batch, 4000 characters
          each. Batch id: <span className="mono">{batchId}</span> (re-sending identical content is safe).
        </p>
        <div className="memory-import-controls">
          <textarea
            aria-label="Memory entries to import"
            rows={6}
            value={draft}
            placeholder={"The user prefers UTC timestamps\n\nProject deploys via ArgoCD, never kubectl apply"}
            onChange={(e) => {
              setDraft(e.target.value);
              setItems([]);
              setSourceName("");
            }}
          />
          <label className="btn btn-sm memory-import-file">
            {"Upload file"}
            <input
              type="file"
              accept=".txt,.md,.json,text/plain,application/json"
              style={{ display: "none" }}
              onChange={(e) => {
                const file = e.target.files?.[0];
                e.target.value = "";
                if (file) void onFile(file);
              }}
            />
          </label>
          <button
            type="button"
            className="btn btn-primary"
            disabled={busy || validationError !== ""}
            onClick={() => void importBatch()}
          >
            {busy ? "Importing…" : `Import ${plural(effectiveItems.length, "item")}`}
          </button>
        </div>
        {validationError !== "" && items.length === 0 && draft.trim() !== "" ? (
          <p className="field-hint memory-import-hint">{validationError}</p>
        ) : null}
        <ImportMessage message={message} isError={isError} />
      </section>

      <section className="memory-section" aria-label="Stored memory">
        <div className="section-head">
          <h3>Stored memory</h3>
          <button type="button" className="btn btn-sm" onClick={() => list.refresh()}>
            Refresh
          </button>
        </div>
        {list.loading && list.data === null ? <p className="field-hint">Loading memory…</p> : null}
        {list.error ? <p className="field-hint">Memory unavailable: {list.error}</p> : null}
        {!list.loading && !list.error && memoryIsEmpty(list) ? (
          <p className="field-hint">No memories stored yet — import some above, or they will accumulate as the agent works.</p>
        ) : null}
        {(list.data?.memories ?? []).map((entry) => (
          <MemoryEntryRow key={entry.id} entry={entry} />
        ))}
      </section>
    </section>
  );
}
