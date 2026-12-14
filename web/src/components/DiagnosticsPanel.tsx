"use client";

// S-426: Settings > Diagnostics (was "Dead letters", S-174/S-227).
//
// Messages between agents that ran out of delivery attempts or expired,
// told the way a person reads them: four figures up top (how many, how
// many in the last day, how many agents, the top cause), the causes as a
// ranked list that doubles as a filter, then one table with names instead
// of ids, the readable cause over the raw reason, and Replay / Delete per
// row or for a selection. Filters (squad, agent, type, time) run on the
// control plane; the cause and the search box filter the loaded list.
//
// Platform-admin only, like the endpoints (GET/POST/DELETE
// /admin/dead-letters...). Bulk actions fan out over the per-item
// endpoints with allSettled (lib/deadLetters), so one failure never aborts
// the batch.

import { useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { apiDelete, apiPost } from "../lib/api";
import { useAuth } from "../lib/auth";
import type { DashboardPayload } from "../lib/dashboard";
import {
  pruneDeadLetterSelection,
  runBulkAction,
  summarizeBulkResults,
  toggleDeadLetterSelection,
  type BulkSummary,
} from "../lib/deadLetters";
import {
  DIAGNOSTICS_WINDOWS,
  deadLetterCause,
  diedAt,
  matchesDeadLetterText,
  summarizeDeadLetters,
  windowSince,
  type DeadLetterCauseKey,
  type DeadLetterSummary,
  type DiagnosticsWindow,
} from "../lib/diagnostics";
import { formatRelativeTime, orText, plural } from "../lib/format";
import { buildDeadLetterQuery, type InboxMessageRow } from "../lib/inbox";
import { useApi } from "../lib/useApi";
import { ConfirmDialog } from "./ConfirmDialog";
import { EmptyState } from "./EmptyState";
import { IconSearch } from "./icons";
import { MetricTile } from "./MetricTile";

type DeadLettersResponse = { dead_letters?: InboxMessageRow[] };

const MESSAGE_TYPES = ["consult", "delegate", "handoff", "ping", "reply"];
const POLL_MS = 60_000;
const LIMIT = 500;

type Names = {
  readonly agent: (id: string) => string;
  readonly squad: (id: string) => string;
};

type Filters = {
  readonly q: string;
  readonly squad: string;
  readonly agent: string;
  readonly type: string;
  readonly window: DiagnosticsWindow;
  readonly cause: DeadLetterCauseKey | "";
};

const NO_FILTERS: Filters = {
  q: "",
  squad: "",
  agent: "",
  type: "",
  window: "",
  cause: "",
};

function useNames(dashboard: DashboardPayload | null | undefined): Names {
  return useMemo(() => {
    const agents = new Map<string, string>();
    const squads = new Map<string, string>();
    for (const sq of dashboard?.squads ?? []) {
      squads.set(sq.id, sq.name);
      for (const a of sq.agents ?? []) agents.set(a.id, a.name);
    }
    return {
      agent: (id: string) => agents.get(id) ?? "Removed agent",
      squad: (id: string) => squads.get(id) ?? "Removed squad",
    };
  }, [dashboard]);
}

function errNote(err: unknown, verb: string): string {
  return err instanceof Error ? `${verb} failed: ${err.message}` : `${verb} failed.`;
}

function Summary({ summary }: { readonly summary: DeadLetterSummary }) {
  const top = summary.causes[0];
  return (
    <div className="metric-grid diag-metrics">
      <MetricTile label="Undelivered" value={summary.total} sub={plural(summary.total, "message")} />
      <MetricTile
        label="Last 24 hours"
        value={summary.lastDay}
        attention={summary.lastDay > 0}
        sub={summary.lastDay > 0 ? "new failures" : "nothing new"}
      />
      <MetricTile label="Agents affected" value={summary.agents} sub="as recipients" />
      <MetricTile label="Top cause" value={top ? top.count : "—"} sub={top ? top.label : "none"} />
    </div>
  );
}

function CauseList({
  summary,
  active,
  onPick,
}: {
  readonly summary: DeadLetterSummary;
  readonly active: DeadLetterCauseKey | "";
  readonly onPick: (key: DeadLetterCauseKey | "") => void;
}) {
  const most = summary.causes[0]?.count ?? 0;
  return (
    <section className="panel-card diag-causes" aria-labelledby="diag-causes-title">
      <div className="panel-card-head">
        <h3 id="diag-causes-title">Causes</h3>
        <span className="panel-card-sub">Pick one to list only its messages.</span>
      </div>
      <ul className="diag-cause-list">
        {summary.causes.map((c) => {
          const on = active === c.key;
          return (
            <li key={c.key}>
              <button
                type="button"
                className={on ? "diag-cause is-active" : "diag-cause"}
                aria-pressed={on}
                onClick={() => onPick(on ? "" : c.key)}
              >
                <span className="diag-cause-text">
                  <span className="diag-cause-label">{c.label}</span>
                  <span className="diag-cause-hint">{c.hint}</span>
                </span>
                <span className="diag-cause-bar" aria-hidden="true">
                  <span
                    style={{
                      width: `${most > 0 ? Math.max(4, (c.count / most) * 100) : 0}%`,
                    }}
                  />
                </span>
                <span className="diag-cause-count mono">{c.count}</span>
              </button>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

function FilterBar({
  filters,
  dashboard,
  onChange,
}: {
  readonly filters: Filters;
  readonly dashboard: DashboardPayload | null | undefined;
  readonly onChange: (patch: Partial<Filters>) => void;
}) {
  const squads = [...(dashboard?.squads ?? [])].sort((a, b) => a.name.localeCompare(b.name));
  const agents = squads
    .filter((s) => !filters.squad || s.id === filters.squad)
    .flatMap((s) => s.agents ?? [])
    .sort((a, b) => a.name.localeCompare(b.name));
  const dirty = Object.entries(filters).some(([k, v]) => v !== NO_FILTERS[k as keyof Filters]);
  return (
    <div className="directory-toolbar diag-toolbar">
      <label className="directory-search">
        <span className="sr-only">Search undelivered messages</span>
        <IconSearch />
        <input
          type="search"
          value={filters.q}
          onChange={(e) => onChange({ q: e.target.value })}
          placeholder="Search causes and reasons"
        />
      </label>
      <label>
        <span className="sr-only">Squad</span>
        <select value={filters.squad} onChange={(e) => onChange({ squad: e.target.value, agent: "" })}>
          <option value="">All squads</option>
          {squads.map((s) => (
            <option key={s.id} value={s.id}>
              {s.name}
            </option>
          ))}
        </select>
      </label>
      <label>
        <span className="sr-only">Agent</span>
        <select value={filters.agent} onChange={(e) => onChange({ agent: e.target.value })}>
          <option value="">All agents</option>
          {agents.map((a) => (
            <option key={a.id} value={a.id}>
              {a.name}
            </option>
          ))}
        </select>
      </label>
      <label>
        <span className="sr-only">Message type</span>
        <select value={filters.type} onChange={(e) => onChange({ type: e.target.value })}>
          <option value="">All types</option>
          {MESSAGE_TYPES.map((t) => (
            <option key={t} value={t}>
              {t}
            </option>
          ))}
        </select>
      </label>
      <label>
        <span className="sr-only">Time</span>
        <select value={filters.window} onChange={(e) => onChange({ window: e.target.value as DiagnosticsWindow })}>
          {DIAGNOSTICS_WINDOWS.map((w) => (
            <option key={w.id} value={w.id}>
              {w.label}
            </option>
          ))}
        </select>
      </label>
      {dirty ? (
        <button type="button" className="btn btn-sm" onClick={() => onChange(NO_FILTERS)}>
          Clear filter
        </button>
      ) : null}
    </div>
  );
}

function DeadLetterRow({
  message,
  names,
  selected,
  expanded,
  busy,
  onSelect,
  onExpand,
  onReplay,
  onDelete,
}: {
  readonly message: InboxMessageRow;
  readonly names: Names;
  readonly selected: boolean;
  readonly expanded: boolean;
  readonly busy: boolean;
  readonly onSelect: () => void;
  readonly onExpand: () => void;
  readonly onReplay: () => void;
  readonly onDelete: () => void;
}) {
  const cause = deadLetterCause(message);
  const when = diedAt(message);
  const to = names.agent(message.to_agent_id);
  const from = message.from_type === "agent" ? names.agent(message.from_id) : "";
  const reason = orText(message.terminal_reason?.trim(), "No reason recorded");
  return (
    <>
      <tr className={selected ? "is-selected" : undefined}>
        <td className="diag-check">
          <input
            type="checkbox"
            checked={selected}
            disabled={busy}
            onChange={onSelect}
            aria-label={`Select the ${message.type} to ${to}`}
          />
        </td>
        <td className="diag-when" title={when ? new Date(when).toLocaleString() : undefined}>
          {formatRelativeTime(when) || "—"}
        </td>
        <td>
          <span className="diag-message">
            <span className="diag-type mono">{message.type}</span>
            <span>
              to <strong>{to}</strong>
              {from ? <> from {from}</> : null}
            </span>
          </span>
          <span className="diag-squad">{names.squad(message.squad_id)}</span>
        </td>
        <td className="diag-cause-cell">
          <span className="diag-cause-name">{cause.label}</span>
          <button type="button" className="diag-reason" aria-expanded={expanded} onClick={onExpand} title={reason}>
            {reason}
          </button>
        </td>
        <td className="num mono">
          {message.attempts}/{message.max_attempts}
        </td>
        <td className="diag-actions">
          <button type="button" className="btn btn-sm" disabled={busy} onClick={onReplay}>
            Replay
          </button>
          <button type="button" className="btn btn-sm btn-danger" disabled={busy} onClick={onDelete}>
            Delete
          </button>
        </td>
      </tr>
      {expanded ? (
        <tr className="diag-detail">
          <td />
          <td colSpan={5}>
            <span className="diag-detail-label">Full reason</span>
            <pre className="diag-reason-full">{reason}</pre>
            <span className="diag-detail-hint">{cause.hint}</span>
          </td>
        </tr>
      ) : null}
    </>
  );
}

// matchesDeadLetterFilters applies the client-side filters: the picked
// cause and the search text.
function matchesDeadLetterFilters(m: InboxMessageRow, cause: Filters["cause"], q: string): boolean {
  return (!cause || deadLetterCause(m).key === cause) && matchesDeadLetterText(m, q);
}

// hasServerFilter: a filter the server applies (squad, agent, type or
// time window) is set.
function hasServerFilter(filters: Filters): boolean {
  return filters.squad !== "" || filters.agent !== "" || filters.type !== "" || filters.window !== "";
}

// deadLetterRequest replays or deletes one dead letter.
function deadLetterRequest(verb: BulkVerb, id: string, token: string): Promise<unknown> {
  return verb === "Replay"
    ? apiPost(`/admin/dead-letters/${id}/replay`, token, {})
    : apiDelete(`/admin/dead-letters/${id}`, token);
}

type BulkVerb = "Replay" | "Delete";

// useBulkRun runs a replay or delete over messages, one request each, and
// keeps the busy flag, the outcome note and the pending delete
// confirmation. onDone runs after a run that reached the server.
function useBulkRun(token: string, onDone: () => void) {
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState("");
  const [deleting, setDeleting] = useState<readonly string[] | null>(null);

  async function run(ids: readonly string[], verb: BulkVerb) {
    if (ids.length === 0 || busy) return;
    setBusy(true);
    setNote("");
    try {
      const results = await runBulkAction([...ids], (id) => deadLetterRequest(verb, id, token));
      setNote(bulkNote(verb, summarizeBulkResults(results)));
      onDone();
    } catch (err) {
      setNote(errNote(err, verb));
    } finally {
      setBusy(false);
      setDeleting(null);
    }
  }

  return { busy, note, deleting, setDeleting, run };
}

function DeleteDialog({
  ids,
  onConfirm,
  onClose,
}: {
  readonly ids: readonly string[];
  readonly onConfirm: () => void;
  readonly onClose: () => void;
}) {
  const one = ids.length === 1;
  return (
    <ConfirmDialog
      title={one ? "Delete this message?" : `Delete ${ids.length} messages?`}
      body="Deleted messages cannot be replayed or recovered."
      confirmLabel={one ? "Delete" : `Delete ${ids.length}`}
      onConfirm={onConfirm}
      onClose={onClose}
    />
  );
}

// bulkNote is the outcome line after a bulk replay or delete.
export function bulkNote(verb: BulkVerb, s: BulkSummary): string {
  const done = verb === "Replay" ? "Replayed" : "Deleted";
  return s.failed === 0
    ? `${done} ${plural(s.succeeded, "message")}.`
    : `${done} ${s.succeeded} of ${s.total}; ${plural(s.failed, "message")} failed.`;
}

function BulkBar({
  count,
  busy,
  onReplay,
  onDelete,
  onClear,
}: {
  readonly count: number;
  readonly busy: boolean;
  readonly onReplay: () => void;
  readonly onDelete: () => void;
  readonly onClear: () => void;
}) {
  return (
    <div className="diag-bulk" role="toolbar" aria-label="Selected messages">
      <span className="diag-bulk-count">{count} selected</span>
      <button type="button" className="btn btn-sm" disabled={busy} onClick={onReplay}>
        {busy ? "Working…" : "Replay selected"}
      </button>
      <button type="button" className="btn btn-sm btn-danger" disabled={busy} onClick={onDelete}>
        Delete selected
      </button>
      <button type="button" className="btn btn-sm btn-ghost" disabled={busy} onClick={onClear}>
        Clear selection
      </button>
    </div>
  );
}

function DeadLetterTable({
  shown,
  names,
  selected,
  allSelected,
  expandedId,
  busy,
  headerCheckbox,
  onSelectAll,
  onSelect,
  onExpand,
  onReplay,
  onDelete,
}: {
  readonly shown: readonly InboxMessageRow[];
  readonly names: Names;
  readonly selected: ReadonlySet<string>;
  readonly allSelected: boolean;
  readonly expandedId: string;
  readonly busy: boolean;
  readonly headerCheckbox: RefObject<HTMLInputElement | null>;
  readonly onSelectAll: (all: boolean) => void;
  readonly onSelect: (id: string) => void;
  readonly onExpand: (id: string) => void;
  readonly onReplay: (id: string) => void;
  readonly onDelete: (id: string) => void;
}) {
  return (
    <div className="table-frame">
      <table className="data-table diag-table">
        <thead>
          <tr>
            <th scope="col" className="diag-check">
              <input
                ref={headerCheckbox}
                type="checkbox"
                checked={allSelected}
                disabled={busy}
                onChange={(e) => onSelectAll(e.target.checked)}
                aria-label="Select all shown messages"
              />
            </th>
            <th scope="col">When</th>
            <th scope="col">Message</th>
            <th scope="col">Cause</th>
            <th scope="col" className="num">
              Tries
            </th>
            <th scope="col">
              <span className="sr-only">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {shown.map((m) => (
            <DeadLetterRow
              key={m.id}
              message={m}
              names={names}
              selected={selected.has(m.id)}
              expanded={expandedId === m.id}
              busy={busy}
              onSelect={() => onSelect(m.id)}
              onExpand={() => onExpand(m.id)}
              onReplay={() => onReplay(m.id)}
              onDelete={() => onDelete(m.id)}
            />
          ))}
        </tbody>
      </table>
    </div>
  );
}

// listView picks what the panel shows: loading, the all-delivered empty
// state (no messages and no server filter), the list (with its filters),
// or nothing.
export function listView(
  loading: boolean,
  hasData: boolean,
  loadedCount: number,
  serverFiltered: boolean,
): "loading" | "delivered" | "list" | "none" {
  if (!hasData) return loading ? "loading" : "none";
  if (loadedCount === 0 && !serverFiltered) return "delivered";
  return "list";
}

// noMatchHint: with messages loaded, the cause or search hid them all;
// with none loaded, the server filters matched none.
function noMatchHint(loadedCount: number): string {
  return loadedCount > 0 ? "Try another cause or search." : "Try another squad, agent, type or time.";
}

function selectionState(
  shown: readonly InboxMessageRow[],
  selected: ReadonlySet<string>,
): { allSelected: boolean; someSelected: boolean } {
  const allSelected = shown.length > 0 && shown.every((m) => selected.has(m.id));
  return { allSelected, someSelected: selected.size > 0 && !allSelected };
}

// useIndeterminate shows a partial selection on the header checkbox.
function useIndeterminate(ref: RefObject<HTMLInputElement | null>, indeterminate: boolean) {
  useEffect(() => {
    if (ref.current) ref.current.indeterminate = indeterminate;
  }, [ref, indeterminate]);
}

function Notices({ error, note }: { readonly error: string | null | undefined; readonly note: string }) {
  return (
    <>
      {error ? <div className="notice error">{error}</div> : null}
      {note ? (
        <output className="notice" aria-live="polite">
          {note}
        </output>
      ) : null}
    </>
  );
}

export function DiagnosticsPanel() {
  const { token, mode } = useAuth();
  const authedToken = mode === "oidc" ? "" : token;
  const [filters, setFilters] = useState<Filters>(NO_FILTERS);
  // The time window is anchored when it changes, so the request path does
  // not move on every render.
  const [anchor, setAnchor] = useState(() => new Date());
  const since = windowSince(filters.window, anchor);
  const path = `/admin/dead-letters${buildDeadLetterQuery({
    squad: filters.squad,
    agent: filters.agent,
    type: filters.type,
    since,
    limit: LIMIT,
  })}`;
  const list = useApi<DeadLettersResponse>(path, POLL_MS);
  const dashboard = useApi<DashboardPayload>("/dashboard", POLL_MS);
  const names = useNames(dashboard.data);

  const [selectedIds, setSelectedIds] = useState<ReadonlySet<string>>(new Set());
  const [expandedId, setExpandedId] = useState("");
  const { busy, note, deleting, setDeleting, run } = useBulkRun(authedToken, () => {
    setSelectedIds(new Set());
    list.refresh();
  });
  const headerCheckbox = useRef<HTMLInputElement>(null);

  const loaded = useMemo(() => list.data?.dead_letters ?? [], [list.data]);
  const summary = useMemo(() => summarizeDeadLetters(loaded, anchor), [loaded, anchor]);
  const shown = useMemo(
    () => loaded.filter((m) => matchesDeadLetterFilters(m, filters.cause, filters.q)),
    [loaded, filters.cause, filters.q],
  );
  const selected = useMemo(() => pruneDeadLetterSelection(selectedIds, shown), [selectedIds, shown]);
  const { allSelected, someSelected } = selectionState(shown, selected);
  useIndeterminate(headerCheckbox, someSelected);

  const update = (patch: Partial<Filters>) => {
    setFilters((f) => ({ ...f, ...patch }));
    if ("window" in patch) setAnchor(new Date());
  };

  const view = listView(list.loading, list.data != null, loaded.length, hasServerFilter(filters));

  return (
    <section className="diagnostics" aria-labelledby="diag-title">
      <div className="diag-head">
        <div>
          <h2 id="diag-title">Undelivered messages</h2>
          <p>
            Messages between agents that ran out of delivery attempts or expired. Replay sends one again; delete removes
            it for good.
          </p>
        </div>
      </div>

      <Notices error={list.error} note={note} />

      {view === "loading" ? <EmptyState title="Loading diagnostics…" hint="Fetching undelivered messages." /> : null}

      {view === "delivered" ? (
        <EmptyState
          title="Every message was delivered"
          hint="Nothing has failed delivery. Messages that run out of attempts or expire will show up here."
        />
      ) : null}

      {view === "list" ? (
        <>
          <Summary summary={summary} />
          {summary.causes.length > 0 ? (
            <CauseList summary={summary} active={filters.cause} onPick={(cause) => update({ cause })} />
          ) : null}
          <FilterBar filters={filters} dashboard={dashboard.data} onChange={update} />

          {selected.size > 0 ? (
            <BulkBar
              count={selected.size}
              busy={busy}
              onReplay={() => void run([...selected], "Replay")}
              onDelete={() => setDeleting([...selected])}
              onClear={() => setSelectedIds(new Set())}
            />
          ) : null}

          {shown.length === 0 ? (
            <EmptyState title="No messages match" hint={noMatchHint(loaded.length)} />
          ) : (
            <DeadLetterTable
              shown={shown}
              names={names}
              selected={selected}
              allSelected={allSelected}
              expandedId={expandedId}
              busy={busy}
              headerCheckbox={headerCheckbox}
              onSelectAll={(all) => setSelectedIds(all ? new Set(shown.map((m) => m.id)) : new Set())}
              onSelect={(id) => setSelectedIds((prev) => toggleDeadLetterSelection(prev, id))}
              onExpand={(id) => setExpandedId((cur) => (cur === id ? "" : id))}
              onReplay={(id) => void run([id], "Replay")}
              onDelete={(id) => setDeleting([id])}
            />
          )}
          {loaded.length >= LIMIT ? (
            <p className="diag-limit">Showing the newest {LIMIT}. Narrow the squad, agent or time to see older ones.</p>
          ) : null}
        </>
      ) : null}

      {deleting ? (
        <DeleteDialog ids={deleting} onConfirm={() => run(deleting, "Delete")} onClose={() => setDeleting(null)} />
      ) : null}
    </section>
  );
}
