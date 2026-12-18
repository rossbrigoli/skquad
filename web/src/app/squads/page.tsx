"use client";

// S-397 (UI v3): squads as cards in the same 348px grid as the agent cards.
// Each card shows the team mark, name, owner, mission, agent count with
// one status dot per agent, and the month-to-date cost.
// The list is GET /squads (admins: ?all=true), joined by id to GET
// /dashboard for agents and owner names and to GET /dashboard/usage for
// cost; all three share the same scope.
//
// S-426: a filter bar like the Agents page: search (name, mission, owner),
// status (Active, Idle, Error, with counts) and owner.

import Link from "next/link";
import { useRouter } from "next/navigation";
import { Suspense, useMemo, useState } from "react";
import { EmptyState } from "../../components/EmptyState";
import { Loading } from "../../components/Loading";
import { IconSearch, IconSquadTeam } from "../../components/icons";
import { Modal, ModalForm } from "../../components/Modal";
import { PromptTemplatePicker } from "../../components/PromptTemplatePicker";
import { apiPost } from "../../lib/api";
import { useAuth } from "../../lib/auth";
import { useApi } from "../../lib/useApi";
import { isPlatformAdmin } from "../../lib/aimodels";
import { useCreationPanel } from "../../lib/useCreationPanel";
import type { Squad } from "../../lib/api";
import type { DashboardPayload, DashboardSquad } from "../../lib/dashboard";
import { agentInitials, costCaption, monthToDateCost, seriesById, squadSummary } from "../../lib/directory";
import { formatMoneyCents } from "../../lib/format";
import { buildSquadDirectory, ownerNameFor, type SquadStatusFilter } from "../../lib/squadDirectory";
import { initialsFor } from "../../lib/usermenu";
import type { DashboardUsagePayload } from "../../lib/usage";
import { Select } from "../../components/Select";
import "../../components/creation-panel.css";
import "./squads.css";

const STATUSES: { id: SquadStatusFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "active", label: "Active" },
  { id: "idle", label: "Idle" },
  { id: "error", label: "Error" },
];

export default function SquadsPage() {
  return (
    <Suspense fallback={<Loading block>Loading squads…</Loading>}>
      <SquadsContent />
    </Suspense>
  );
}

function SquadsContent() {
  const { token, user } = useAuth();
  // S-166: platform admins see every squad.
  const isAdmin = isPlatformAdmin(user?.role);
  const squads = useApi<Squad[]>(isAdmin ? "/squads?all=true" : "/squads");
  const dashboard = useApi<DashboardPayload>("/dashboard");
  const usage = useApi<DashboardUsagePayload>("/dashboard/usage?days=30");
  const items = useMemo(() => squads.data ?? [], [squads.data]);
  const panel = useCreationPanel("newSquad");
  const router = useRouter();
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState<SquadStatusFilter>("all");
  const [ownerId, setOwnerId] = useState("");
  const dashSquads = useMemo(
    () => new Map((dashboard.data?.squads ?? []).map((sq) => [sq.id, sq])),
    [dashboard.data],
  );
  const directory = useMemo(
    () => buildSquadDirectory(items, dashSquads, user?.id, { query, status, ownerId }),
    [items, dashSquads, user?.id, query, status, ownerId],
  );
  const filtered = query.trim() !== "" || status !== "all" || ownerId !== "";
  const clearFilter = () => {
    setQuery("");
    setStatus("all");
    setOwnerId("");
  };
  const squadSeries = useMemo(() => seriesById(usage.data?.by_squad), [usage.data]);
  const currency = usage.data?.currency ?? "USD";
  const caption = costCaption(usage.data?.mtd_start);

  return (
    <>
      <div className="section-head squad-directory-heading">
        <h1 className="page-title" style={{ margin: 0 }}>
          Squads <span className="page-count">{squads.data ? items.length : ""}</span>
        </h1>
        <button type="button" className="btn btn-primary" onClick={panel.show}>
          + New squad
        </button>
      </div>
      {squads.error ? <div className="notice error">{squads.error}</div> : null}
      {items.length > 0 ? (
        <div className="directory-toolbar squad-filters">
          <label className="directory-search">
            <span className="sr-only">Search squads</span>
            <IconSearch />
            <input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Search squads"
            />
          </label>
          <fieldset className="segmented" aria-label="Status">
            {STATUSES.map((s) => (
              <button
                key={s.id}
                type="button"
                className={status === s.id ? "segmented-btn active" : "segmented-btn"}
                aria-pressed={status === s.id}
                onClick={() => setStatus(s.id)}
              >
                {s.label} <span className="mono">{directory.counts[s.id]}</span>
              </button>
            ))}
          </fieldset>
          <label className="squad-owner-filter">
            <span className="sr-only">Owner</span>
            <Select
              value={ownerId}
              onChange={setOwnerId}
              options={[{ value: "", label: "All owners" }, ...directory.owners.map((o) => ({ value: o.id, label: o.name }))]}
            />
          </label>
          {filtered ? (
            <button type="button" className="btn btn-sm" onClick={clearFilter}>
              Clear filter
            </button>
          ) : null}
        </div>
      ) : null}
      {items.length > 0 && directory.squads.length === 0 ? (
        <EmptyState title="No squads match" hint="Try another search, status or owner." />
      ) : null}
      {squads.loading && !squads.data ? (
        <Loading block>Loading squads…</Loading>
      ) : items.length === 0 ? (
        <EmptyState
          title="No squads yet"
          hint="Create a team of agents that share a mission and a task board."
          action={
            <button type="button" className="btn btn-primary" onClick={panel.show}>
              + Create your first squad
            </button>
          }
        />
      ) : (
        <div className="squad-card-grid">
          {directory.squads.map((squad) => (
            <SquadCard
              key={squad.id}
              squad={squad}
              dash={dashSquads.get(squad.id)}
              canAdd={!!user?.id && user.id === squad.owner_id}
              ownerName={ownerNameFor(squad, dashSquads.get(squad.id), user?.id)}
              myInitials={initialsFor(user?.name, user?.email)}
              costLabel={
                usage.data
                  ? formatMoneyCents(monthToDateCost(squadSeries.get(squad.id), usage.data.mtd_start), currency)
                  : undefined
              }
              costCaption={caption}
            />
          ))}
        </div>
      )}
      {panel.open ? (
        <SquadCreateModal
          onClose={panel.close}
          onCreated={(squad) => {
            panel.close();
            squads.refresh();
            router.push(`/squads/${squad.id}`);
          }}
          token={token}
        />
      ) : null}
    </>
  );
}

function SquadCard({
  squad,
  dash,
  ownerName,
  canAdd,
  myInitials,
  costLabel,
  costCaption,
}: {
  readonly squad: Squad;
  readonly dash: DashboardSquad | undefined;
  readonly ownerName: string;
  readonly canAdd: boolean;
  readonly myInitials: string;
  readonly costLabel?: string;
  readonly costCaption: string;
}) {
  const summary = squadSummary(dash);
  const mission = (squad.mission ?? "").trim();
  return (
    <article className="squad-directory-item">
      <Link href={`/squads/${squad.id}`} className="squad-card" prefetch={false}>
        <span className="squad-card-head">
          <span className="squad-card-mark" aria-hidden="true">
            <IconSquadTeam size={26} />
          </span>
          <span className="squad-card-id">
            <span className="squad-card-name" title={squad.name}>
              {squad.name}
            </span>
            <span className="squad-card-owner">
              <span className="squad-card-owner-avatar" aria-hidden="true">
                {ownerName === "you" ? myInitials : agentInitials(ownerName)}
              </span>
              Owned by {ownerName}
            </span>
          </span>
        </span>
        <p className={mission ? "squad-card-mission" : "squad-card-mission is-empty"}>
          {mission || "No mission set"}
        </p>
        <span className="squad-card-foot">
          <span className="squad-card-count">
            <span className="mono">{summary.agents}</span> {summary.agents === 1 ? "agent" : "agents"}
          </span>
          {summary.agents > 0 ? (
            <span className="squad-card-dots" title={summary.label}>
              <span className="sr-only">{summary.label}</span>
              {summary.dots.map((bucket, i) => (
                // Dots are positional (sorted by bucket); index keys are stable.
                <span key={`${bucket}-${i}`} className={`squad-card-dot is-${bucket}`} />
              ))}
            </span>
          ) : null}
          {costLabel ? (
            <span className="squad-card-cost">
              <span className="agent-tile-label">{costCaption}</span>
              <span className="mono">{costLabel}</span>
            </span>
          ) : null}
        </span>
      </Link>
      {canAdd && dash && summary.agents === 0 ? (
        <Link href={`/squads/${squad.id}?newAgent=1`} className="btn squad-first-agent" prefetch={false}>
          + Add first agent<span className="sr-only"> to {squad.name}</span>
        </Link>
      ) : null}
    </article>
  );
}

function SquadCreateModal({
  onClose,
  onCreated,
  token,
}: {
  readonly onClose: () => void;
  readonly onCreated: (squad: Squad) => void;
  readonly token: string;
}) {
  const [name, setName] = useState("");
  const [mission, setMission] = useState("");
  const [prompt, setPrompt] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  return (
    <Modal title="New squad" wider panel onClose={() => { if (!busy) onClose(); }}>
      <ModalForm
        busy={busy}
        error={error}
        onCancel={onClose}
        submitLabel="Create squad"
        submitDisabled={name.trim() === ""}
        onSubmit={async () => {
          setBusy(true);
          setError("");
          try {
            const created = await apiPost<Squad>("/squads", token, {
              name: name.trim(),
              mission: mission.trim(),
              prompt: prompt.trim(),
            });
            onCreated(created);
          } catch (err) {
            setError(err instanceof Error ? err.message : "create failed");
            setBusy(false);
          }
        }}
      >
        <label className="field">
          <span>Name</span>
          <input value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. release-team" autoFocus />
        </label>
        <label className="field">
          <span>Mission <small>(optional)</small></span>
          <textarea value={mission} onChange={(e) => setMission(e.target.value)} placeholder="What this squad is for" />
        </label>
        <PromptTemplatePicker target="squad" currentPrompt={prompt} onApply={(content) => setPrompt(content)} />
        <label className="field">
          <span>Squad context (optional)</span>
          <textarea
            className="prompt-tall"
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder="Operating instructions for every agent in this squad"
          />
          <small className="field-hint">
            Shared by all agents in this squad. You can edit this later in squad settings.
          </small>
        </label>
      </ModalForm>
    </Modal>
  );
}
