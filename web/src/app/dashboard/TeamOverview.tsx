"use client";

import Link from "next/link";
import { useState } from "react";
import { reportingGroups, type AgentNode } from "../../components/AgentTiles";
import { Select } from "../../components/Select";
import { StatusChip } from "../../components/StatusChip";
import type { Agent } from "../../lib/api";
import type { DashboardSquad } from "../../lib/dashboard";
import { agentInitials } from "../../lib/directory";
import { plural } from "../../lib/format";
import { agentHref } from "../../lib/menu";
import { agentStatus, statusLabels } from "../../lib/status";
import styles from "./TeamOverview.module.css";

function TeamRow({ agent, reports = [] }: { readonly agent: Agent; readonly reports?: readonly AgentNode[] }) {
  const status = agentStatus(agent);
  return (
    <li>
      <Link
        className={styles.agent}
        href={agentHref(agent.squad_id, agent.id)}
        prefetch={false}
        aria-label={`${agent.name}, ${statusLabels[status]}`}
      >
        <span className="agent-tile-avatar" aria-hidden="true">{agentInitials(agent.name)}</span>
        <span className={styles.name} title={agent.name}>{agent.name}</span>
        <StatusChip status={status} />
      </Link>
      {reports.length > 0 && (
        <ul aria-label={`Direct reports to ${agent.name}`}>
          {reports.map((node) => <TeamRow key={node.agent.id} {...node} />)}
        </ul>
      )}
    </li>
  );
}

export function TeamOverview({ squads }: { readonly squads: readonly DashboardSquad[] }) {
  const [selected, setSelected] = useState("");
  const squad = squads.find((item) => item.id === selected) ?? squads[0];
  if (!squad) return null;
  const agents = squad.agents ?? [];
  const { teams, independent } = reportingGroups(agents);
  const count = plural(agents.length, "agent");
  const href = `/squads/${squad.id}`;
  return (
    <section className={`card ${styles.overview}`} aria-label="Team overview">
      <div className={`dashboard-section-head ${styles.header}`}>
        {squads.length > 1 ? (
          <>
            <Select
              aria-label="Dashboard squad"
              value={squad.id}
              options={squads.map(({ id, name }) => ({ value: id, label: name }))}
              onChange={setSelected}
            />
            <Link className="dashboard-section-sub" href={href} prefetch={false} aria-label={`Open ${squad.name}, ${count}`}>
              {count} →
            </Link>
          </>
        ) : (
          <>
            <h2><Link href={href} prefetch={false}>{squad.name}</Link></h2>
            <span className="dashboard-section-sub">{count}</span>
          </>
        )}
      </div>
      {agents.length === 0 ? (
        <p className={styles.empty}>No agents in this squad yet.</p>
      ) : (
        <ul className={styles.tree} key={squad.id} aria-label={`Agents in ${squad.name}`}>
          {teams.map((node) => <TeamRow key={node.agent.id} {...node} />)}
          {independent.map(({ agent }) => <TeamRow key={agent.id} agent={agent} />)}
        </ul>
      )}
    </section>
  );
}
