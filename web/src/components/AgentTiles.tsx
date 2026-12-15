"use client";

// THE reusable agent card (S-211, S-242): the dashboard, the squad Overview
// and the Agents directory all render AgentTile/AgentTilesGrid, so the
// surfaces can never drift.
//
// S-397 (UI v3) anatomy, top to bottom:
//   * initials avatar, name and role on one line each (never wrapping), and
//     the status chip on the right;
//   * what the agent is doing: the current task, else the last one, as
//     `REF · title`, clamped to two lines;
//   * a footer with the model, the month-to-date cost and, when the caller
//     has usage, a 14-day activity sparkline.
// Cards sit in a 348px auto-fill grid (.agent-tile-grid), wide enough for
// typical agent names on one line. The S-242 running halo is gone: the
// status chip says "Running"; failed agents keep a red border.

import Link from "next/link";
import { Fragment, useId, type ReactNode } from "react";
import { RuntimePresence } from "./RuntimePresence";
import { StatusChip } from "./StatusChip";
import { agentNeedsSetup } from "../lib/agentLlm";
import { agentInitials, type ActivityBar } from "../lib/directory";
import { agentStatus, type StatusKey } from "../lib/status";
import type { Agent, AgentTaskBrief } from "../lib/api";
import { orText, plural } from "../lib/format";
import { agentHref } from "../lib/menu";
import styles from "./AgentTiles.module.css";

type SetupHint = "Setup needed" | "Check setup";
type Reporting = { readonly manager?: string; readonly count: number };

export function AgentSetupChip({ hint = "Setup needed", id }: { readonly hint?: SetupHint; readonly id?: string }) {
  const pending = hint === "Setup needed";
  return (
    <span id={id} className={pending ? "chip chip-pending" : "chip chip-idle"}>
      {hint}
    </span>
  );
}

// agentTileClass maps a status to the tile modifier class. Kept exported
// so the class contract is unit-testable without rendering.
// S-242: optional `variant` appends a `agent-tile--<variant>` hook so
// embedding pages (e.g. the dashboard) can style tiles contextually.
export function agentTileClass(status: StatusKey, variant?: string): string {
  const parts = ["agent-tile"];
  if (variant) parts.push(`agent-tile--${variant}`);
  if (status === "running") parts.push("agent-tile--running");
  if (status === "error") parts.push("agent-tile--failed");
  return parts.join(" ");
}

// agentTaskLine picks the task to display (running/current beats last) and
// formats it as `REF · title`. The ref falls back to a short id prefix
// when the backend hasn't assigned a human ref. Returns null when the
// agent has no task at all; the card then says so in muted text.
export function agentTaskLine(agent: Pick<Agent, "current_task" | "last_task">): string | null {
  const task: AgentTaskBrief | null | undefined = agent.current_task ?? agent.last_task;
  if (!task?.id) return null;
  // S6606: explicit ternary: an empty ref must fall back to the id
  // prefix just like a missing one, so plain `??` would change behavior.
  const ref = task.ref ? task.ref : task.id.slice(0, 8);
  const title = (task.title ?? "").trim();
  if (!title) return ref;
  return `${ref} · ${title}`;
}

// ActivityBars: a 14-bar sparkline of daily token volume. Bars scale to the
// busiest day; quiet days keep a 2px stub so the baseline stays visible.
export function ActivityBars({ bars }: { readonly bars: readonly ActivityBar[] }) {
  const max = Math.max(0, ...bars.map((b) => b.value));
  const active = bars.filter((b) => b.value > 0).length;
  return (
    <span className="agent-tile-spark">
      <span className="sr-only">{`Active on ${active} of the last ${bars.length} days`}</span>
      {bars.map((bar) => (
        <span
          key={bar.day}
          className={bar.value > 0 ? "agent-tile-spark-bar" : "agent-tile-spark-bar is-quiet"}
          style={{ height: `${max > 0 && bar.value > 0 ? Math.max(4, Math.round((bar.value / max) * 22)) : 2}px` }}
        />
      ))}
    </span>
  );
}

export function AgentTile({
  agent,
  href,
  costLabel,
  costCaption = "Cost",
  activity,
  setupHint,
  reporting,
  variant,
}: {
  readonly agent: Agent;
  readonly href: string;
  // S-230: optional cost figure, shown in the footer under costCaption
  // (e.g. "Cost, Dec"). Omitted on the squad Overview screen.
  readonly costLabel?: string;
  readonly costCaption?: string;
  // S-397: daily activity for the sparkline (see lib/directory activityBars).
  readonly activity?: readonly ActivityBar[];
  readonly setupHint?: SetupHint;
  readonly reporting?: Reporting;
  // S-242: optional styling hook (see agentTileClass).
  readonly variant?: string;
}) {
  const status = agentStatus(agent);
  const hintId = useId();
  const reportingId = useId();
  const descriptions = [setupHint && hintId, reporting && reportingId].filter(Boolean).join(" ");
  const taskLine = agentTaskLine(agent);
  const hasFoot = Boolean(agent.model) || Boolean(costLabel) || Boolean(activity);
  // S-427: no prefetch. A page of tiles prefetched one dynamic route each,
  // all at load time on the same server that answers /proxy, which slowed
  // the page's own data. Links in other lists and cards do the same.
  return (
    <Link
      href={href}
      prefetch={false}
      className={agentTileClass(status, variant)}
      aria-label={`${agent.name}, ${status}`}
      aria-describedby={descriptions || undefined}
    >
      <span className="agent-tile-head">
        <span className="agent-tile-avatar" aria-hidden="true">
          {agentInitials(agent.name)}
        </span>
        <span className="agent-tile-id">
          <span className="agent-tile-name" title={agent.name}>
            {agent.name}
          </span>
          <span className="agent-tile-role" title={orText(agent.role, undefined)}>
            {agent.role ? agent.role : "No role set"}
          </span>
        </span>
        <span className="agent-tile-status">
          <StatusChip status={status} />
          <RuntimePresence agent={agent} />
        </span>
      </span>
      <span className={setupHint ? `agent-tile-now ${styles.withHint}` : "agent-tile-now"}>
        {taskLine ? (
          <span className="agent-tile-task" title={taskLine}>
            {taskLine}
          </span>
        ) : (
          <span className="agent-tile-quiet">No tasks yet</span>
        )}
        {setupHint && <AgentSetupChip id={hintId} hint={setupHint} />}
      </span>
      {hasFoot ? (
        <span className="agent-tile-foot">
          {agent.model ? (
            <span className="agent-tile-model" title={agent.model}>
              <span className="agent-tile-label">Model</span>
              <span className="agent-tile-value">{agent.model}</span>
            </span>
          ) : null}
          {costLabel ? (
            <span className="agent-tile-cost">
              <span className="agent-tile-label">{costCaption}</span>
              <span className="agent-tile-value mono">{costLabel}</span>
            </span>
          ) : null}
          {activity ? <ActivityBars bars={activity} /> : null}
        </span>
      ) : null}
      {reporting && (
        <span id={reportingId} className={styles.reporting}>
          {reporting.manager && <span>Reports to <strong>{reporting.manager}</strong></span>}
          {reporting.count > 0 && <span>{plural(reporting.count, "direct report")}</span>}
        </span>
      )}
    </Link>
  );
}

export type AgentNode = { agent: Agent; reports: AgentNode[] };
type RenderTile = (agent: Agent, reporting?: Reporting) => ReactNode;

// Preserve the input order of roots and siblings, even if a report appears
// before its manager. A filtered-out manager never creates a phantom card.
export function reportingGroups(agents: readonly Agent[]) {
  const nodes = new Map<string, AgentNode>();
  for (const agent of agents) nodes.set(agent.id, { agent, reports: [] });
  const roots: AgentNode[] = [];
  for (const node of nodes.values()) {
    const manager = nodes.get(node.agent.reports_to_agent_id ?? "");
    if (manager && manager !== node && manager.agent.squad_id === node.agent.squad_id) {
      manager.reports.push(node);
    } else {
      roots.push(node);
    }
  }
  const teams = roots.filter((root) => root.reports.length > 0);
  // Every agent has at most one manager, so a cycle cannot be reached
  // from a root. Keep any such malformed records in the ordinary grid.
  const grouped = new Set(teams);
  for (const node of grouped) {
    for (const report of node.reports) grouped.add(report);
  }
  return { teams, independent: [...nodes.values()].filter((node) => !grouped.has(node)) };
}

function AgentBranch({ node, manager, renderTile }: {
  readonly node: AgentNode;
  readonly manager?: string;
  readonly renderTile: RenderTile;
}) {
  const { agent, reports } = node;
  return (
    <li className={styles.branch}>
      <div className={styles.group}>
        {renderTile(agent, { manager, count: reports.length })}
        {reports.length > 0 && (
          <ul className={styles.reports} aria-label={`Direct reports to ${agent.name}`}>
            {reports.map((report) => (
              <AgentBranch key={report.agent.id} node={report} manager={agent.name} renderTile={renderTile} />
            ))}
          </ul>
        )}
      </div>
    </li>
  );
}

function squadTile(agent: Agent, reporting?: Reporting) {
  return (
    <AgentTile
      agent={agent}
      href={agentHref(agent.squad_id, agent.id)}
      setupHint={agentNeedsSetup(agent) ? "Setup needed" : undefined}
      reporting={reporting}
    />
  );
}

export function AgentTilesGrid({ agents, renderTile = squadTile }: {
  readonly agents: readonly Agent[];
  readonly renderTile?: RenderTile;
}) {
  const { teams, independent } = reportingGroups(agents);
  return (
    <>
      {teams.length > 0 && (
        <ul className={styles.hierarchy} aria-label="Agent reporting hierarchy">
          {teams.map((node) => <AgentBranch key={node.agent.id} node={node} renderTile={renderTile} />)}
        </ul>
      )}
      {(independent.length > 0 || teams.length === 0) && (
        <div className="agent-tile-grid">
          {independent.map(({ agent }) => <Fragment key={agent.id}>{renderTile(agent)}</Fragment>)}
        </div>
      )}
    </>
  );
}
