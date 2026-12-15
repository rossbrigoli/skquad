"use client";

// S-397 (UI v3): the Agents directory. Every agent the user can see, as the
// shared agent cards, grouped by squad. Replaces the Agents menu group's
// child items. Search matches name, role and model; the status filter shows
// how many agents fall in each bucket for the current search.
//
// Scope comes from GET /dashboard: platform admins see every squad, other
// users the squads they own plus the ones granted to them. Costs and
// activity come from GET /dashboard/usage (same scope).

import Link from "next/link";
import { useEffect, useMemo, useState } from "react";
import { AgentFormModal } from "../../components/AgentForm";
import { useAgentModelAccess } from "../../components/AgentModelSetup";
import { AgentTile, AgentTilesGrid } from "../../components/AgentTiles";
import { EmptyState } from "../../components/EmptyState";
import { Loading } from "../../components/Loading";
import { IconSearch } from "../../components/icons";
import { apiPost, type Agent } from "../../lib/api";
import { agentDraftKey, readAgentDraft, writeAgentDraft, type AgentDraft } from "../../lib/agentDraft";
import { parseAgentFlavors, type AgentFlavorsPayload } from "../../lib/agentFlavors";
import { useAuth } from "../../lib/auth";
import type { DashboardPayload } from "../../lib/dashboard";
import {
  agentCardFigures,
  buildAgentDirectory,
  costCaption,
  seriesById,
  type AgentBucketFilter,
} from "../../lib/directory";
import { formatMoneyCents } from "../../lib/format";
import { agentHref } from "../../lib/menu";
import type { DashboardUsagePayload } from "../../lib/usage";
import { useApi } from "../../lib/useApi";
import { Select } from "../../components/Select";

const POLL_MS = 30_000;

const BUCKETS: { id: AgentBucketFilter; label: string }[] = [
  { id: "all", label: "All" },
  { id: "running", label: "Running" },
  { id: "idle", label: "Idle" },
  { id: "error", label: "Error" },
];

export default function AgentsPage() {
  const dashboard = useApi<DashboardPayload>("/dashboard", POLL_MS);
  const usage = useApi<DashboardUsagePayload>("/dashboard/usage?days=30", POLL_MS);
  const [query, setQuery] = useState("");
  const [bucket, setBucket] = useState<AgentBucketFilter>("all");
  const [squadId, setSquadId] = useState("");
  const { token, user } = useAuth();
  // S-476: only fetch creation data for the selected squad. Dashboard
  // summaries lack the model and identity IDs needed for manager hints.
  const [creatingIn, setCreatingIn] = useState<{
    id: string;
    name: string;
    draftKey: string;
    draft?: AgentDraft;
  } | null>(null);
  const access = useAgentModelAccess(!!creatingIn);
  const flavors = useApi<AgentFlavorsPayload>(creatingIn ? "/agent-flavors" : "");
  const members = useApi<Agent[]>(creatingIn ? `/squads/${creatingIn.id}/agents` : "", 0, { resetOnPathChange: true });
  // S-431: /agents?status=error (the dashboard's "Agents in error" tile)
  // opens with that status filter on.
  useEffect(() => {
    const status = new URLSearchParams(window.location.search).get("status");
    // eslint-disable-next-line react-hooks/set-state-in-effect
    if (status === "running" || status === "idle" || status === "error") setBucket(status);
  }, []);

  const directory = useMemo(
    () => buildAgentDirectory(dashboard.data, { query, bucket, squadId }),
    [dashboard.data, query, bucket, squadId],
  );
  const agentSeries = useMemo(() => seriesById(usage.data?.by_agent), [usage.data]);
  const squads = [...(dashboard.data?.squads ?? [])].sort((a, b) => a.name.localeCompare(b.name));
  const total = squads.reduce((n, s) => n + (s.agents?.length ?? 0), 0);
  const currency = usage.data?.currency ?? "USD";
  const caption = costCaption(usage.data?.mtd_start);
  const filtered = query.trim() !== "" || bucket !== "all" || squadId !== "";

  return (
    <>
      <div className="section-head">
        <h1 className="page-title" style={{ margin: 0 }}>
          Agents <span className="page-count">{dashboard.data ? total : ""}</span>
        </h1>
      </div>
      {dashboard.error ? <div className="notice error">{dashboard.error}</div> : null}
      {dashboard.loading && !dashboard.data ? <Loading block>Loading agents…</Loading> : null}

      {total > 0 ? (
        <div className="directory-toolbar">
          <label className="directory-search">
            <span className="sr-only">Search agents</span>
            <IconSearch />
            <input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Search by name, role or model"
            />
          </label>
          <fieldset className="segmented" aria-label="Status">
            {BUCKETS.map((b) => (
              <button
                key={b.id}
                type="button"
                className={bucket === b.id ? "segmented-btn active" : "segmented-btn"}
                aria-pressed={bucket === b.id}
                onClick={() => setBucket(b.id)}
              >
                {b.label}{" "}
                <span className="mono">{directory.counts[b.id]}</span>
              </button>
            ))}
          </fieldset>
          <label>
            <span className="sr-only">Squad</span>
            <Select
              value={squadId}
              onChange={setSquadId}
              options={[{ value: "", label: "All squads" }, ...squads.map((s) => ({ value: s.id, label: s.name }))]}
            />
          </label>
          {filtered ? (
            <button
              type="button"
              className="btn btn-sm"
              onClick={() => {
                setQuery("");
                setBucket("all");
                setSquadId("");
              }}
            >
              Clear filter
            </button>
          ) : null}
        </div>
      ) : null}

      {!dashboard.loading && total === 0 && !dashboard.error ? (
        <EmptyState
          title="No agents yet"
          hint="Agents live in squads. Open a squad and add an agent from its Agents tab."
          action={
            <Link href="/squads" className="btn btn-primary">
              Go to squads
            </Link>
          }
        />
      ) : null}
      {total > 0 && directory.shown === 0 ? (
        <EmptyState title="No agents match" hint="Try another search, status or squad." />
      ) : null}

      {directory.groups.map(({ squad, agents }) => (
        <section key={squad.id} className="directory-group" aria-label={squad.name}>
          <div className="directory-group-head">
            <h2>
              <Link href={`/squads/${squad.id}`} prefetch={false}>{squad.name}</Link>
            </h2>
            <span className="directory-group-meta">
              <span className="mono">{squad.agents?.length ?? 0}</span>{" "}
              {(squad.agents?.length ?? 0) === 1 ? "agent" : "agents"}
            </span>
            {squad.owner_name ? <span className="directory-group-meta">Owner: {squad.owner_name}</span> : null}
            {user && squad.owner_id === user.id && (
              <button
                type="button"
                className="btn btn-sm directory-group-action"
                aria-label={`New agent in ${squad.name}`}
                onClick={() => {
                  const draftKey = agentDraftKey(user.id, squad.id);
                  setCreatingIn({ id: squad.id, name: squad.name, draftKey, draft: readAgentDraft(draftKey) });
                }}
              >
                + New agent
              </button>
            )}
          </div>
          <AgentTilesGrid
            agents={agents}
            renderTile={(agent, reporting) => {
              const figures = agentCardFigures(agent.id, usage.data, agentSeries);
              // Dashboard summaries omit binding IDs. A missing label can
              // also mean the model registry was temporarily unavailable.
              return (
                <AgentTile
                  key={agent.id}
                  agent={agent}
                  reporting={reporting}
                  href={agentHref(squad.id, agent.id)}
                  setupHint={agent.model?.trim() ? undefined : "Check setup"}
                  costLabel={usage.data ? formatMoneyCents(figures.cost, currency) : undefined}
                  costCaption={caption}
                  activity={usage.data ? figures.bars : undefined}
                />
              );
            }}
          />
        </section>
      ))}
      {creatingIn && (
        <AgentFormModal
          title={`New agent in ${creatingIn.name}`}
          submitLabel="Create agent"
          agents={members.data ?? []}
          access={access}
          draft={creatingIn.draft}
          onSaveDraft={(draft) => writeAgentDraft(creatingIn.draftKey, draft)}
          flavors={parseAgentFlavors(flavors.data)}
          onClose={() => setCreatingIn(null)}
          onSubmit={async (values) => {
            await apiPost<Agent>(`/squads/${creatingIn.id}/agents`, token, values);
            writeAgentDraft(creatingIn.draftKey);
            setCreatingIn(null);
            dashboard.refresh();
          }}
        />
      )}
    </>
  );
}
