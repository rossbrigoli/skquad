"use client";

// Audit & metering (TG-9 slice C; UI v3 S-402).
//
// Audit log: one row of filter controls (search, squad, agent, resource,
// decision, time preset), removable chips with Clear filters, and a table
// of Timestamp / Who / What happened / On / Decision with "Load older
// events". Filtering and paging run on the control plane
// (GET /audit?paged=1, lib/auditView). Against an older control plane
// the reply is a plain array: the page then filters the fetched window in
// the browser and offers no Load older.
//
// Resource metering: per-resource calls and cost (S-269), platform admins.
//
// Scoping mirrors the backend: platform admins query every squad (squad
// optional); squad owners pick one of their squads.

import { useEffect, useMemo, useState } from "react";
import { AuthGate } from "../../components/AuthGate";
import { AppShell } from "../../components/AppShell";
import { EmptyState } from "../../components/EmptyState";
import { useAuth } from "../../lib/auth";
import { isPlatformAdmin } from "../../lib/aimodels";
import { useApi } from "../../lib/useApi";
import { apiGet, type Squad } from "../../lib/api";
import type { DashboardPayload } from "../../lib/dashboard";
import { deriveDecision, deriveTier, filterAuditEntries, type DecisionKind } from "../../lib/audit";
import {
  AUDIT_RANGES,
  DEFAULT_AUDIT_FILTERS,
  auditStamp,
  buildAuditQueryPath,
  decisionChip,
  describeAudit,
  keyedSegments,
  matchesAuditText,
  onParty,
  parseAuditPage,
  rangeSince,
  resourceTypeLabel,
  whoParty,
  type AuditQueryFilters,
  type AuditRange,
  type AuditView,
  type Party,
  type Segment,
} from "../../lib/auditView";
import {
  listResourceMeteringPath,
  parseResourceMeteringRows,
  resourceMeteringTotals,
} from "../../lib/resourceMetering";
import { formatMoney, formatRelativeTime, orText } from "../../lib/format";

type Tab = "log" | "metering";

type Option = { id: string; name: string };

const DECISIONS: readonly { id: "" | DecisionKind; label: string }[] = [
  { id: "", label: "All" },
  { id: "allow", label: "Allowed" },
  { id: "deny", label: "Denied" },
  { id: "pending", label: "Pending" },
];

function SearchIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
      <circle cx="11" cy="11" r="7" />
      <path d="m20 20-3.5-3.5" />
    </svg>
  );
}

function ClockIcon() {
  return (
    <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.75" aria-hidden="true">
      <circle cx="12" cy="12" r="9" />
      <path d="M12 7v5l3 2" />
    </svg>
  );
}

function Chevron() {
  return (
    <svg className="filter-select-chevron" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" aria-hidden="true">
      <path d="m6 9 6 6 6-6" />
    </svg>
  );
}

// FilterSelect is a native select dressed as the canvas filter button:
// a muted label, the current value and a chevron.
function FilterSelect({
  label,
  value,
  options,
  anyLabel,
  onChange,
  icon,
}: {
  readonly label: string;
  readonly value: string;
  readonly options: readonly Option[];
  readonly anyLabel?: string;
  readonly onChange: (id: string) => void;
  readonly icon?: React.ReactNode;
}) {
  // Size the select to the shown value (a native select sizes to its
  // longest option); the chevron sits in the 18px right padding.
  const shown = options.find((o) => o.id === value)?.name ?? anyLabel ?? "";
  const width = `calc(${Math.min(Math.max(shown.length, 3), 22)}ch + 18px)`;
  return (
    <label className="filter-select">
      {icon}
      {label ? <span className="filter-select-label">{label}</span> : null}
      <select
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-label={`${label || "Time range"} filter`}
        style={{ width }}
      >
        {anyLabel !== undefined ? <option value="">{anyLabel}</option> : null}
        {options.map((o) => (
          <option key={o.id} value={o.id}>
            {o.name}
          </option>
        ))}
      </select>
      <Chevron />
    </label>
  );
}

function CopyId({ id, label }: { readonly id: string; readonly label: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      type="button"
      className="copy-id"
      aria-label={`Copy ${label} ID`}
      onClick={(e) => {
        e.stopPropagation();
        void navigator.clipboard?.writeText(id).then(
          () => setCopied(true),
          () => setCopied(false),
        );
      }}
    >
      {copied ? "copied" : "copy ID"}
    </button>
  );
}

function PartyCell({ party, kind }: { readonly party: Party; readonly kind: string }) {
  return (
    <div className="audit-party">
      <span>{party.name}</span>
      {party.sub || party.copyId ? (
        <span className="audit-party-sub">
          {party.sub}
          {party.sub && party.copyId ? " · " : null}
          {party.copyId ? <CopyId id={party.copyId} label={kind} /> : null}
        </span>
      ) : null}
    </div>
  );
}

function segmentClass(segment: Segment): string | undefined {
  if (segment.kind === "code") return "mono audit-code";
  if (segment.kind === "name") return "audit-name";
  return undefined;
}

function EventText({ entry }: { readonly entry: AuditView }) {
  return (
    <>
      {keyedSegments(describeAudit(entry)).map(({ key, segment }) => (
        <span key={key} className={segmentClass(segment)}>
          {segment.text}
        </span>
      ))}
    </>
  );
}

function DecisionCell({ entry }: { readonly entry: AuditView }) {
  const chip = decisionChip(entry);
  if (!chip) return <span className="audit-none">—</span>;
  return <span className={`chip chip-${chip.kind}`}>{chip.label}</span>;
}

function Stamp({ iso }: { readonly iso: string | undefined }) {
  const s = auditStamp(iso);
  return (
    <div className="audit-stamp mono" title={iso}>
      <span>{s.date}</span>
      <span>{s.time}</span>
    </div>
  );
}

function AuditTable({
  entries,
  onSelect,
  selectedId,
}: {
  readonly entries: AuditView[];
  readonly onSelect: (entry: AuditView) => void;
  readonly selectedId: string | null;
}) {
  return (
    <div className="panel-card audit-card">
      <table className="data-table audit-table">
        <thead>
          <tr>
            <th scope="col">Timestamp</th>
            <th scope="col">Who</th>
            <th scope="col">What happened</th>
            <th scope="col">On</th>
            <th scope="col">Decision</th>
          </tr>
        </thead>
        <tbody>
          {entries.map((entry) => (
            <tr
              key={entry.id}
              className={selectedId === entry.id ? "selected" : undefined}
              onClick={() => onSelect(entry)}
              tabIndex={0}
              aria-selected={selectedId === entry.id}
              onKeyDown={(e) => {
                if (e.key === "Enter" || e.key === " ") {
                  e.preventDefault();
                  onSelect(entry);
                }
              }}
            >
              <td>
                <Stamp iso={entry.timestamp} />
              </td>
              <th scope="row">
                <PartyCell party={whoParty(entry)} kind="actor" />
              </th>
              <td>
                <EventText entry={entry} />
              </td>
              <td>
                <PartyCell party={onParty(entry)} kind="resource" />
              </td>
              <td>
                <DecisionCell entry={entry} />
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function EventDetail({ entry, onClose }: { readonly entry: AuditView; readonly onClose: () => void }) {
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);
  const decision = deriveDecision(entry);
  const tier = deriveTier(entry);
  const who = whoParty(entry);
  const on = onParty(entry);
  const stamp = auditStamp(entry.timestamp);
  return (
    <aside className="panel-card audit-detail" aria-label="Event detail">
      <div className="audit-detail-head">
        <h2>Event detail</h2>
        <button type="button" className="btn btn-sm" onClick={onClose} aria-label="Close event detail">
          Close
        </button>
      </div>
      <p className="audit-detail-text">
        <EventText entry={entry} />
      </p>
      <dl>
        <dt>When</dt>
        <dd className="mono">
          {stamp.date} {stamp.time}
        </dd>
        <dt>Who</dt>
        <dd>
          <PartyCell party={who} kind="actor" />
        </dd>
        <dt>On</dt>
        <dd>
          <PartyCell party={on} kind="resource" />
        </dd>
        <dt>Squad</dt>
        <dd>{orText(entry.squad_name, "—")}</dd>
        <dt>Decision</dt>
        <dd>
          <DecisionCell entry={entry} />{" "}
          {decision.code ? <span className="mono entity-meta">{decision.code}</span> : null}
        </dd>
        <dt>Risk tier</dt>
        <dd>{tier || "—"}</dd>
        <dt>Action</dt>
        <dd className="mono">{entry.action}</dd>
      </dl>
      <details className="audit-raw">
        <summary>Raw metadata</summary>
        <pre className="mono audit-meta">{JSON.stringify(entry.metadata ?? {}, null, 2)}</pre>
      </details>
    </aside>
  );
}

function ResourceMeteringPanel({ since, isAdmin }: { readonly since: string; readonly isAdmin: boolean }) {
  if (!isAdmin) {
    return (
      <EmptyState
        title="Platform-admin view"
        hint="Per-resource metering (calls and cost per registered resource) is restricted to platform admins."
      />
    );
  }
  return <ResourceMeteringTable since={since} />;
}

function ResourceMeteringTable({ since }: { readonly since: string }) {
  const metering = useApi<unknown>(listResourceMeteringPath(since || undefined));
  const rows = parseResourceMeteringRows(metering.data);
  const totals = resourceMeteringTotals(rows);

  if (metering.loading && !metering.data) {
    return <EmptyState title="Loading metering…" hint="Fetching per-resource usage rollups." />;
  }
  if (metering.error) {
    return <div className="notice error">{metering.error}</div>;
  }
  if (rows.length === 0) {
    return <EmptyState title="No resource usage" hint="No metered resource activity in this window." />;
  }
  return (
    <>
      <p className="entity-meta">
        {totals.calls} calls across {totals.resources} resources ·{" "}
        <span className="mono">{formatMoney(totals.cost, totals.currency || "USD")}</span> billed
        (non-metered resources bill an explicit 0 per call).
      </p>
      <div className="panel-card audit-card">
        <table className="data-table audit-table">
          <thead>
            <tr>
              <th scope="col">Resource</th>
              <th scope="col">Type</th>
              <th scope="col">Metered</th>
              <th scope="col">Calls</th>
              <th scope="col">Cost</th>
              <th scope="col">Last seen</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr key={row.resourceId}>
                <td>
                  {row.name || (
                    <>
                      <span className="entity-meta">Deleted resource</span> <CopyId id={row.resourceId} label="resource" />
                    </>
                  )}
                </td>
                <td>{resourceTypeLabel(row.resourceType)}</td>
                <td>{row.metered ? "yes" : "no"}</td>
                <td>{row.calls}</td>
                <td className="mono">{formatMoney(row.cost, row.currency || "USD")}</td>
                <td className="mono" title={row.lastSeen}>
                  {row.lastSeen ? formatRelativeTime(row.lastSeen) : "—"}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  );
}

type Chip = { key: keyof AuditQueryFilters; label: string };

// The active filters as removable chips (the default time range is not one).
function auditFilterChips(
  filters: AuditQueryFilters,
  isAdmin: boolean,
  options: { readonly squads: Option[]; readonly agents: Option[]; readonly resources: Option[] },
): Chip[] {
  const nameOf = (opts: Option[], id: string) => opts.find((o) => o.id === id)?.name ?? "Unknown";
  const chips: Chip[] = [];
  const q = filters.q.trim();
  if (q) chips.push({ key: "q", label: `Search: ${q}` });
  if (filters.squadId && isAdmin) chips.push({ key: "squadId", label: `Squad: ${nameOf(options.squads, filters.squadId)}` });
  if (filters.agentId) chips.push({ key: "agentId", label: `Agent: ${nameOf(options.agents, filters.agentId)}` });
  if (filters.resourceId) chips.push({ key: "resourceId", label: `Resource: ${nameOf(options.resources, filters.resourceId)}` });
  if (filters.decision) {
    chips.push({ key: "decision", label: `Decision: ${DECISIONS.find((d) => d.id === filters.decision)?.label}` });
  }
  if (filters.range !== DEFAULT_AUDIT_FILTERS.range) {
    chips.push({ key: "range", label: AUDIT_RANGES.find((r) => r.id === filters.range)?.label ?? "" });
  }
  return chips;
}

// The audit log's own filters: search, squad, agent, resource, decision.
function LogFilters({
  filters,
  isAdmin,
  squads,
  agents,
  resources,
  onChange,
}: {
  readonly filters: AuditQueryFilters;
  readonly isAdmin: boolean;
  readonly squads: Option[];
  readonly agents: Option[];
  readonly resources: Option[];
  readonly onChange: (patch: Partial<AuditQueryFilters>) => void;
}) {
  return (
    <>
      <label className="audit-search">
        <span className="sr-only">Search events</span>
        <SearchIcon />
        <input
          type="search"
          value={filters.q}
          placeholder="Search events, people, agents, resources"
          onChange={(e) => onChange({ q: e.target.value })}
        />
      </label>
      <FilterSelect
        label="Squad"
        value={filters.squadId}
        options={squads}
        anyLabel={isAdmin ? "Any" : "Select…"}
        onChange={(id) => onChange({ squadId: id, agentId: "" })}
      />
      <FilterSelect label="Agent" value={filters.agentId} options={agents} anyLabel="Any" onChange={(id) => onChange({ agentId: id })} />
      <FilterSelect
        label="Resource"
        value={filters.resourceId}
        options={resources}
        anyLabel="Any"
        onChange={(id) => onChange({ resourceId: id })}
      />
      <div className="segmented" role="radiogroup" aria-label="Decision">
        {DECISIONS.map((d) => (
          <label key={d.id || "all"} className={filters.decision === d.id ? "segmented-btn active" : "segmented-btn"}>
            <input
              type="radio"
              name="audit-decision"
              value={d.id}
              checked={filters.decision === d.id}
              onChange={() => onChange({ decision: d.id })}
            />
            {d.label}
          </label>
        ))}
      </div>
    </>
  );
}

// Event count, active filter chips and Clear filters.
function FilterSummary({
  count,
  more,
  chips,
  onRemove,
  onClear,
}: {
  readonly count: number;
  readonly more: boolean;
  readonly chips: Chip[];
  readonly onRemove: (key: keyof AuditQueryFilters) => void;
  readonly onClear: () => void;
}) {
  return (
    <div className="audit-summary">
      <span>
        {count}
        {more ? "+" : ""} {count === 1 && !more ? "event" : "events"}
      </span>
      {chips.map((c) => (
        <span key={c.key} className="filter-chip">
          {c.label}
          <button type="button" aria-label={`Remove ${c.label} filter`} onClick={() => onRemove(c.key)}>
            ×
          </button>
        </span>
      ))}
      {chips.length > 0 ? (
        <button type="button" className="link-button" onClick={onClear}>
          Clear filters
        </button>
      ) : null}
    </div>
  );
}

// The log tab's body: a prompt, a loading or error state, or the table.
function AuditLog({
  needsSquad,
  loading,
  error,
  filtered,
  legacy,
  entries,
  selected,
  onSelect,
  hasMore,
  olderLoading,
  olderError,
  onLoadOlder,
}: {
  readonly needsSquad: boolean;
  readonly loading: boolean;
  readonly error: string;
  readonly filtered: boolean;
  readonly legacy: boolean;
  readonly entries: AuditView[];
  readonly selected: AuditView | null;
  readonly onSelect: (entry: AuditView | null) => void;
  readonly hasMore: boolean;
  readonly olderLoading: boolean;
  readonly olderError: string;
  readonly onLoadOlder: () => void;
}) {
  if (needsSquad) {
    return <EmptyState title="Pick a squad" hint="Squad audit history is scoped to squads you own." />;
  }
  if (loading) {
    return <EmptyState title="Loading audit log…" hint="Fetching recent audited events." />;
  }
  if (error) {
    return <div className="notice error">{error}</div>;
  }
  if (entries.length === 0) {
    return (
      <EmptyState
        title="No matching events"
        hint={filtered ? "Widen the time range or clear filters." : "Nothing was audited in this time range."}
      />
    );
  }
  return (
    <div className="audit-layout">
      <div className="audit-main">
        <AuditTable entries={entries} selectedId={selected?.id ?? null} onSelect={onSelect} />
        <div className="audit-foot">
          <span>
            Showing {entries.length}
            {legacy ? " (filtered in the browser: this control plane predates server-side audit filters)" : ""}
          </span>
          {hasMore ? (
            <button type="button" className="btn" onClick={onLoadOlder} disabled={olderLoading}>
              {olderLoading ? "Loading…" : "Load older events"}
            </button>
          ) : null}
        </div>
        {olderError ? <div className="notice error">{olderError}</div> : null}
      </div>
      {selected ? <EventDetail entry={selected} onClose={() => onSelect(null)} /> : null}
    </div>
  );
}

type Older = { path: string; entries: AuditView[]; cursor: string; loading: boolean; error: string };

export default function AuditPage() {
  const { user, token } = useAuth();
  const isAdmin = isPlatformAdmin(user?.role);
  const [tab, setTab] = useState<Tab>("log");
  const [filters, setFilters] = useState<AuditQueryFilters>({ ...DEFAULT_AUDIT_FILTERS });
  // The time preset is anchored when the filters change, so the query
  // path does not move on every render.
  const [anchor, setAnchor] = useState(() => Date.now());
  const [selected, setSelected] = useState<AuditView | null>(null);
  const [older, setOlder] = useState<Older | null>(null);

  const updateFilters = (patch: Partial<AuditQueryFilters>) => {
    setFilters((f) => ({ ...f, ...patch }));
    setAnchor(Date.now());
    setSelected(null);
  };

  const squads = useApi<Squad[]>(isAdmin ? "/squads?all=true" : "/squads");
  const dashboard = useApi<DashboardPayload>("/dashboard");

  const squadOptions: Option[] = (squads.data ?? []).map((s) => ({ id: s.id, name: s.name }));
  const agentOptions: Option[] = useMemo(() => {
    const all = (dashboard.data?.squads ?? [])
      .filter((s) => !filters.squadId || s.id === filters.squadId)
      .flatMap((s) => s.agents ?? []);
    return all.map((a) => ({ id: a.id, name: a.name })).sort((a, b) => a.name.localeCompare(b.name));
  }, [dashboard.data, filters.squadId]);
  const resourceOptions: Option[] = useMemo(
    () =>
      (dashboard.data?.resources ?? [])
        .map((r) => ({ id: r.id, name: r.name }))
        .sort((a, b) => a.name.localeCompare(b.name)),
    [dashboard.data],
  );

  const path = buildAuditQueryPath(filters, isAdmin, anchor);
  const audit = useApi<unknown>(tab === "log" ? path : "");
  const page = parseAuditPage(audit.data);

  // Legacy control plane: filter the fetched window in the browser.
  const firstEntries = useMemo(() => {
    if (!page.legacy) return page.entries;
    const since = rangeSince(filters.range, anchor);
    return filterAuditEntries(page.entries, {
      agentId: filters.agentId,
      resourceId: filters.resourceId,
      decision: filters.decision,
      since: since || undefined,
    }).filter((e) => matchesAuditText(e, filters.q));
  }, [page.entries, page.legacy, filters, anchor]);

  const olderHere = older && older.path === path ? older : null;
  const entries = olderHere ? [...firstEntries, ...olderHere.entries] : firstEntries;
  const nextCursor = olderHere ? olderHere.cursor : page.nextCursor;

  async function loadOlder() {
    if (!nextCursor) return;
    const base = olderHere ?? { path, entries: [], cursor: nextCursor, loading: false, error: "" };
    setOlder({ ...base, loading: true, error: "" });
    try {
      const data = await apiGet<unknown>(buildAuditQueryPath(filters, isAdmin, anchor, nextCursor), token);
      const next = parseAuditPage(data);
      setOlder({ path, entries: [...base.entries, ...next.entries], cursor: next.nextCursor, loading: false, error: "" });
    } catch (err) {
      setOlder({ ...base, loading: false, error: err instanceof Error ? err.message : String(err) });
    }
  }

  const needsSquad = !isAdmin && !filters.squadId;
  const chips = auditFilterChips(filters, isAdmin, { squads: squadOptions, agents: agentOptions, resources: resourceOptions });

  return (
    <AuthGate>
      <AppShell>
        <h1 className="page-title">Audit &amp; metering</h1>
        <div className="tabs">
          <button type="button" className={tab === "log" ? "active" : ""} onClick={() => setTab("log")}>
            Audit log
          </button>
          <button type="button" className={tab === "metering" ? "active" : ""} onClick={() => setTab("metering")}>
            Resource metering
          </button>
        </div>

        <div className="audit-filters" role="search" aria-label="Audit filters">
          <div className="audit-filter-row">
            {tab === "log" ? (
              <LogFilters
                filters={filters}
                isAdmin={isAdmin}
                squads={squadOptions}
                agents={agentOptions}
                resources={resourceOptions}
                onChange={updateFilters}
              />
            ) : null}
            <div className="audit-range">
              <FilterSelect
                label=""
                icon={<ClockIcon />}
                value={filters.range}
                options={AUDIT_RANGES.map((r) => ({ id: r.id, name: r.label }))}
                onChange={(id) => updateFilters({ range: id as AuditRange })}
              />
            </div>
          </div>
          {tab === "log" && !needsSquad ? (
            <FilterSummary
              count={entries.length}
              more={Boolean(nextCursor)}
              chips={chips}
              onRemove={(key) => updateFilters({ [key]: DEFAULT_AUDIT_FILTERS[key] })}
              onClear={() => updateFilters({ ...DEFAULT_AUDIT_FILTERS, squadId: isAdmin ? "" : filters.squadId })}
            />
          ) : null}
        </div>

        {tab === "metering" ? (
          <ResourceMeteringPanel since={rangeSince(filters.range, anchor)} isAdmin={isAdmin} />
        ) : (
          <AuditLog
            needsSquad={needsSquad}
            loading={audit.loading && !audit.data}
            error={audit.error}
            filtered={chips.length > 0}
            legacy={page.legacy}
            entries={entries}
            selected={selected}
            onSelect={setSelected}
            hasMore={Boolean(nextCursor)}
            olderLoading={olderHere?.loading ?? false}
            olderError={olderHere?.error ?? ""}
            onLoadOlder={() => {
              void loadOlder();
            }}
          />
        )}
      </AppShell>
    </AuthGate>
  );
}
