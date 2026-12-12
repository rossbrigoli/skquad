"use client";

import { useEffect, useRef } from "react";
import { Collapsible } from "./Collapsible";
import { useApi } from "../lib/useApi";
import type { AgentBuiltinToolView, AgentGrantToolView, AgentToolsView } from "../lib/api";
import { BUILTIN_TOOL_DESCRIPTIONS } from "../lib/toolsPage";

// Read-only list of the tools this agent gets, on the agent's Settings tab.
//
// Source of truth: GET /agents/{id}/tools (control-plane
// internal/httpapi/agent_tools_view.go). The control plane computes
// availability from the platform-wide built-in flags, this agent's active
// grants (browser → Web Browser grant, web_fetch → system-web grant) and the
// squad board policy (leader-only board verbs); grant-derived tools mirror
// the runtime's synthetic_tools.py. The page never rebuilds those rules.
//
// A control plane older than the web image answers 404; the section then
// hides instead of breaking the tab (chart/image skew). Any other failure
// shows the error with a retry, so a broken view is never mistaken for
// "this page lists no tools".

// Descriptions the Settings > Tools catalog does not carry yet; any other
// unknown name falls back to no description.
const EXTRA_DESCRIPTIONS: Record<string, string> = {
  wait_for: "Wake the agent once when an external HTTPS condition is true or a deadline passes.",
  "board.create_task": "Create a task on the squad board (backlog by default).",
  "board.assign": "Assign a board task to itself, or to another agent with a leader capability.",
  "board.claim": "Claim a task from the squad board.",
  "board.complete": "Finish its task, into review or done per the self-approval policy.",
  "board.block": "Mark its task blocked, with a reason.",
  "board.unblock": "Return its own blocked task to TO DO.",
  "board.reopen": "Reopen a done task it was assigned.",
  "board.request_changes": "Send an in-review task back with requested changes.",
  "board.approve": "Approve another agent's in-review task.",
};

const GRANT_TOOL_DESCRIPTIONS: Record<string, string> = {
  rest_call: "Call granted REST APIs through the tool gateway.",
  mcp_list: "List the tools of granted MCP servers.",
  mcp_call: "Call a tool on a granted MCP server through the tool gateway.",
  ssh_exec: "Run commands on granted SSH hosts through the terminal service.",
};

const REASONS: Record<string, string> = {
  disabled_by_platform: "disabled platform-wide (Settings → Tools)",
  needs_browser_grant: "needs a Web Browser grant (+ Grant access → Tools)",
  needs_web_grant: "needs a web grant (system-web)",
  gateway_not_configured: "the tool gateway is not configured",
  requires_leader_capability: "needs a leader capability in the squad board policy",
  leader_approval_disabled: "leader approval is off in the squad board policy",
};

function describe(name: string): string {
  return (BUILTIN_TOOL_DESCRIPTIONS as Record<string, string>)[name] ?? EXTRA_DESCRIPTIONS[name] ?? "";
}

function reasonText(reason: string | undefined): string {
  if (!reason) return "not available";
  return REASONS[reason] ?? reason.replaceAll("_", " ");
}

type Row = { key: string; name: string; description: string; meta?: string; source: string; reason?: string };

function builtinRow(t: AgentBuiltinToolView): Row {
  return { key: `builtin:${t.name}`, name: t.name, description: describe(t.name), meta: t.note, source: "built-in", reason: t.reason };
}

function grantRow(t: AgentGrantToolView): Row {
  return {
    key: `grant:${t.name}`,
    name: t.name,
    description: GRANT_TOOL_DESCRIPTIONS[t.name] ?? "",
    meta: t.note,
    source: `from ${t.resource_type} grant`,
    reason: t.reason,
  };
}

function ToolRows({ rows, showReason }: Readonly<{ rows: Row[]; showReason: boolean }>) {
  return (
    <div className="entity-list">
      {rows.map((r) => (
        <div key={r.key} className="entity-row" data-testid={`agent-tool-${r.name}`}>
          <div className="entity-main">
            <span className="entity-title mono">{r.name}</span>
            {r.description ? <span className="entity-meta">{r.description}</span> : null}
            {showReason ? <span className="entity-meta">{reasonText(r.reason)}</span> : null}
            {!showReason && r.meta ? <span className="entity-meta">{r.meta}</span> : null}
          </div>
          <div className="entity-side">
            <span className="entity-meta">{r.source}</span>
          </div>
        </div>
      ))}
    </div>
  );
}

export function AgentToolsSection({ agentId, grantsKey }: Readonly<{ agentId: string; grantsKey: string }>) {
  const tools = useApi<AgentToolsView>(`/agents/${agentId}/tools`, 0);
  const { refresh } = tools;
  // Grants decide browser / web_fetch / grant tools: refetch when they change
  // (skip the mount, which useApi already fetched).
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    refresh();
  }, [grantsKey, refresh]);

  // 404 = control plane without this endpoint (older image): hide.
  if (tools.error && tools.errorStatus === 404) return null;
  if (tools.error) {
    return (
      <section style={{ marginTop: "var(--space-5)" }} data-testid="agent-tools-section">
        <div className="section-head">
          <h2>Built-in tools</h2>
        </div>
        <div className="notice error" role="alert">
          Could not load this agent&apos;s tools: {tools.error}{" "}
          <button type="button" className="btn btn-sm" onClick={refresh}>
            Retry
          </button>
        </div>
      </section>
    );
  }
  if (!tools.data || !Array.isArray(tools.data.builtin)) return null;
  const builtin = tools.data.builtin;
  const grantTools = Array.isArray(tools.data.grant_tools) ? tools.data.grant_tools : [];
  const available = [...builtin.filter((t) => t.available).map(builtinRow), ...grantTools.filter((t) => t.available).map(grantRow)];
  const unavailable = [
    ...builtin.filter((t) => !t.available).map(builtinRow),
    ...grantTools.filter((t) => !t.available).map(grantRow),
  ];

  return (
    <section style={{ marginTop: "var(--space-5)" }} data-testid="agent-tools-section">
      <div className="section-head">
        <h2>Built-in tools</h2>
        <span className="entity-meta">{available.length} available</span>
      </div>
      <p className="field-hint">
        What this agent&apos;s runtime gets, per platform policy and this agent&apos;s grants.
      </p>
      {available.length === 0 ? (
        <p className="field-hint">No tools are available to this agent.</p>
      ) : (
        <ToolRows rows={available} showReason={false} />
      )}
      {unavailable.length > 0 ? (
        <Collapsible id="agent-tools-unavailable" title={`Not available to this agent (${unavailable.length})`}>
          <ToolRows rows={unavailable} showReason />
        </Collapsible>
      ) : null}
    </section>
  );
}
