"use client";

import Link from "next/link";
import { useParams } from "next/navigation";
import { ActivityFeed } from "../../../components/ActivityFeed";
import { SquadAgentCreation } from "../../../components/SquadAgentCreation";
import { parseAuditPage } from "../../../lib/auditView";
import { AgentTilesGrid } from "../../../components/AgentTiles";
import { Collapsible } from "../../../components/Collapsible";
import { Loading } from "../../../components/Loading";
import { MetricTile } from "../../../components/MetricTile";
import { StatusChip } from "../../../components/StatusChip";
import { WakeLatencyPanel } from "../../../components/WakeLatencyPanel";
import { useApi } from "../../../lib/useApi";
import { formatCost, formatRelativeTime, leaseState } from "../../../lib/format";
import { workInFlight } from "../../../lib/squadStats";
import "../squads.css";
import type { Agent, BoardPayload, MeteringSummary, AuditEntry } from "../../../lib/api";

export default function SquadCockpitPage() {
  const params = useParams<{ id: string }>();
  const squadId = String(params?.id ?? "");
  const agents = useApi<Agent[]>(`/squads/${squadId}/agents`, 15000);
  const board = useApi<BoardPayload>(`/squads/${squadId}/board`, 15000);
  const metering = useApi<MeteringSummary>(`/squads/${squadId}/metering`, 30000);
  // S-474: the paged read names people and things, and quiet=1 leaves out
  // bookkeeping such as metering.
  const audit = useApi<unknown>(`/squads/${squadId}/audit?paged=1&quiet=1&limit=30`, 30000);

  const agentItems = agents.data || [];
  const tasks = board.data?.tasks || [];
  const empty = !!agents.data && !agentItems.length;
  const running = tasks.filter((task) => leaseState(task) === "running");
  const stalled = tasks.filter((task) => leaseState(task) === "stalled");
  const wip = workInFlight(tasks);
  const done = tasks.filter((task) => task.status === "done");
  const busyAgents = agentItems.filter((agent) => (agent.status ?? "") === "busy");
  const errorAgents = agentItems.filter((agent) => {
    const s = (agent.status ?? "").toLowerCase();
    return s === "error" || s === "failed";
  });

  const agentName = (id?: string) =>
    agentItems.find((agent) => agent.id === id)?.name ?? (id ? id.slice(0, 8) : "unassigned");

  const taskHref = (taskId: string) => `/squads/${squadId}/tasks/${taskId}`;

  // S-189/S4624: suffix templates hoisted out of the JSX to avoid nesting.
  const agentErrSuffix = errorAgents.length > 0 ? ` · ${errorAgents.length} error` : "";
  const stallSuffix = stalled.length > 0 ? ` · ${stalled.length} stalled` : "";

  return (
    <>
      {/* S-416: the squad header (name, tabs) comes from AppShell. */}
      {(agents.loading && !agents.data) || (board.loading && !board.data) ? (
        <Loading block>Loading squad overview…</Loading>
      ) : !empty || tasks.length > 0 ? (
        <div className="metric-grid squad-metrics">
          <MetricTile
            label="Agents"
            value={agentItems.length}
            sub={`${busyAgents.length} busy · ${agentItems.length - busyAgents.length - errorAgents.length} idle${agentErrSuffix}`}
            attention={errorAgents.length > 0}
          />
          <MetricTile
            label="Work in flight"
            value={running.length}
            sub={`${wip.open} open · ${wip.blocked} blocked${stallSuffix}`}
            attention={stalled.length > 0}
          />
          <MetricTile
            label="Squad spend"
            value={metering.loading && !metering.data ? <Loading compact label="Loading squad spend…" /> : formatCost(metering.data)}
            sub={metering.error ? "owner and platform admins only" : "lifetime"}
          />
          <MetricTile label="Tasks done" value={done.length} sub={`of ${tasks.length} total`} />
        </div>
      ) : null}

      {/* S-170: the "Live runs" section was removed. It only ever
          tracked board-task leases — chat turns never create task
          executions, so it read "empty" while agents were visibly
          talking, and the "Work in flight" tile above already carries
          the running count. The Stalled section below stays because it
          is actionable (expired leases need a human). */}

      {/* S-211: the inline Configuration section was removed. The
          mission now lives on the Settings tab's Squad Context section
          (above the context editor) and is saved together with it in
          one action. */}

      {stalled.length > 0 ? (
        <section style={{ marginTop: "var(--space-5)" }}>
          <h2 style={{ fontSize: "var(--text-lg)", margin: "0 0 var(--space-3)" }}>Stalled</h2>
          <div className="entity-list">
            {stalled.map((task) => (
              <Link key={task.id} href={taskHref(task.id)} className="entity-row">
                <div className="entity-main">
                  <span className="entity-title">{task.title}</span>
                  <span className="entity-meta">
                    last held by {agentName(task.assignee_agent_id)} · lease expired {formatRelativeTime(task.lease_expires_at)}
                  </span>
                </div>
                <div className="entity-side">
                  <StatusChip status="stalled" />
                </div>
              </Link>
            ))}
          </div>
        </section>
      ) : null}

      <section style={{ marginTop: "var(--space-5)" }}>
        <SquadAgentCreation squadId={squadId} agents={agentItems} empty={empty} onCreated={agents.refresh} />
        {agents.error ? <div className="notice error">{agents.error}</div> : null}
        {agentItems.length > 0 && <AgentTilesGrid agents={agentItems} />}
      </section>

      {/* S-354: wake-latency SLO surface (owner/admin data; the panel
          degrades to a quiet note for other members). */}
      {!empty && !agents.loading && <WakeLatencyPanel squadId={squadId} agentName={agentName} />}

      <Collapsible id="squad-recent-activity" title="Recent activity">
        {audit.loading && !audit.data ? (
          <Loading>Loading recent activity…</Loading>
        ) : (
          <ActivityFeed
            squadId={squadId}
            entries={parseAuditPage(audit.data).entries}
            emptyTitle="No recorded activity yet"
            emptyHint="Actions on tasks, agents and grants show up here as they happen."
            max={15}
            nameFor={(entry: AuditEntry) => rosterName(entry, agentItems)}
          />
        )}
      </Collapsible>

      {/* S-304: the Danger zone moved from the Overview tab to the
          Settings tab, where destructive squad actions live. */}
    </>
  );
}

// S-474: the paged audit names its actors; an agent row from before
// that (or one the server could not name) still reads as the roster
// name rather than "Unknown agent".
function rosterName(entry: AuditEntry, roster: readonly Agent[]): string | undefined {
  if (entry.actor_type !== "agent" || entry.actor_display) return undefined;
  return roster.find((a) => a.id === entry.actor_id)?.name;
}
