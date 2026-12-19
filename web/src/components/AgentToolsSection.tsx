"use client";

import { useEffect, useRef, useState } from "react";
import { Loading } from "./Loading";
import { Collapsible } from "./Collapsible";
import { useApi } from "../lib/useApi";
import type { AgentBuiltinToolView, AgentGrantToolView, AgentToolsView } from "../lib/api";
import { PLATFORM_DISABLED_LABEL, builtinGrantErrorText, builtinToolDescription } from "../lib/builtinGrants";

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
//
// S-390 (ADR-0023): a built-in the agent does not hold (reason
// not_granted) gets a Grant action that writes through the Built-in tools
// section's state (same set operation, same If-Match write path). It is
// offered only for a name the /builtin-grants view lists in a group, so
// it never offers a grant that cannot succeed: browser follows the Web
// Browser resource grant and points there instead; a platform-disabled
// tool is labelled, with no button. The button is disabled with
// aria-disabled (it keeps focus while the write runs); on success the
// outcome is announced and focus moves to the heading, since the row
// leaves the list.

const GRANT_TOOL_DESCRIPTIONS: Record<string, string> = {
  rest_call: "Call granted REST APIs through the tool gateway.",
  mcp_list: "List the tools of granted MCP servers.",
  mcp_call: "Call a tool on a granted MCP server through the tool gateway.",
  ssh_exec: "Run commands on granted SSH hosts through the terminal service.",
};

const REASONS: Record<string, string> = {
  disabled_by_platform: PLATFORM_DISABLED_LABEL,
  not_granted: "not granted to this agent",
  needs_browser_grant: "needs a Web Browser grant (+ Grant access → Tools)",
  // A control plane before S-390 (no reason_kind): web_fetch needs the
  // agent's own system-web grant (+ Grant access → Tools).
  needs_web_grant: "needs a web grant (system-web)",
  gateway_not_configured: "the tool gateway is not configured",
  requires_leader_capability: "needs a leader capability in the squad board policy",
  leader_approval_disabled: "leader approval is off in the squad board policy",
};

// Fallbacks by reason_kind for a reason code this web does not know.
const REASON_KINDS: Record<string, string> = {
  not_granted: "not granted to this agent",
  disabled_by_platform: PLATFORM_DISABLED_LABEL,
  gated_by_other_grant: "needs another grant",
  gateway_not_configured: "the tool gateway is not configured",
  squad_policy: "restricted by the squad board policy",
};

// Since S-390 (a control plane that sends reason_kind) system-web follows
// the web_fetch grant: needs_web_grant then remains only for a granted
// web_fetch whose system-web resource is missing or inactive, which only
// a platform admin can fix.
const NEEDS_WEB_GRANT_S390 = "ask a platform admin: web_fetch is granted, but the system-web resource is missing or inactive";

function reasonText(reason: string | undefined, reasonKind?: string): string {
  if (!reason) return "not available";
  if (reason === "needs_web_grant" && reasonKind) return NEEDS_WEB_GRANT_S390;
  return REASONS[reason] ?? (reasonKind ? REASON_KINDS[reasonKind] : undefined) ?? reason.replaceAll("_", " ");
}

type Row = {
  key: string;
  name: string;
  description: string;
  meta?: string;
  source: string;
  reason?: string;
  reasonKind?: string;
  builtin: boolean;
};

function builtinRow(t: AgentBuiltinToolView): Row {
  return {
    key: `builtin:${t.name}`,
    name: t.name,
    description: builtinToolDescription(t.name),
    meta: t.note,
    source: "built-in",
    reason: t.reason,
    reasonKind: t.reason_kind,
    builtin: true,
  };
}

function isNotGranted(r: Row): boolean {
  return r.builtin && (r.reason === "not_granted" || r.reasonKind === "not_granted");
}

function grantRow(t: AgentGrantToolView): Row {
  return {
    key: `grant:${t.name}`,
    name: t.name,
    description: GRANT_TOOL_DESCRIPTIONS[t.name] ?? "",
    meta: t.note,
    source: `from ${t.resource_type} grant`,
    reason: t.reason,
    reasonKind: t.reason_kind,
    builtin: false,
  };
}

// BuiltinGrantAction: how the section grants a built-in. grantable holds
// the names the /builtin-grants view lists in a group (absent while that
// view is not loaded, or on a control plane without it: no Grant buttons).
export type BuiltinGrantAction = {
  readonly grantable: ReadonlySet<string>;
  readonly busy: boolean;
  readonly grant: (name: string) => Promise<void>;
};

function ToolRows({
  rows,
  showReason,
  action,
  onGrant,
}: Readonly<{ rows: Row[]; showReason: boolean; action?: BuiltinGrantAction; onGrant?: (name: string) => void }>) {
  return (
    <div className="entity-list">
      {rows.map((r) => (
        <div key={r.key} className="entity-row" data-testid={`agent-tool-${r.name}`}>
          <div className="entity-main">
            <span className="entity-title mono">{r.name}</span>
            {r.description ? <span className="entity-meta">{r.description}</span> : null}
            {showReason ? <span className="entity-meta entity-meta-wrap">{reasonText(r.reason, r.reasonKind)}</span> : null}
            {!showReason && r.meta ? <span className="entity-meta">{r.meta}</span> : null}
          </div>
          <div className="entity-side">
            <span className="entity-meta">{r.source}</span>
            {showReason && action && onGrant && isNotGranted(r) && action.grantable.has(r.name) ? (
              <button
                type="button"
                className="btn btn-sm"
                aria-disabled={action.busy ? true : undefined}
                aria-label={`Grant ${r.name}`}
                onClick={() => {
                  if (!action.busy) onGrant(r.name);
                }}
              >
                Grant
              </button>
            ) : null}
          </div>
        </div>
      ))}
    </div>
  );
}

export function AgentToolsSection({
  agentId,
  grantsKey,
  builtinGrant,
}: Readonly<{ agentId: string; grantsKey: string; builtinGrant?: BuiltinGrantAction }>) {
  const tools = useApi<AgentToolsView>(`/agents/${agentId}/tools`, 0);
  const { refresh } = tools;
  const [grantError, setGrantError] = useState("");
  const [grantNote, setGrantNote] = useState("");
  const headingRef = useRef<HTMLHeadingElement>(null);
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
          <h2>Effective tools</h2>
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
  if (tools.loading && !tools.data) return <Loading>Loading effective tools…</Loading>;
  if (!tools.data || !Array.isArray(tools.data.builtin)) return null;
  const builtin = tools.data.builtin;
  const grantTools = Array.isArray(tools.data.grant_tools) ? tools.data.grant_tools : [];
  const available = [...builtin.filter((t) => t.available).map(builtinRow), ...grantTools.filter((t) => t.available).map(grantRow)];
  const unavailable = [
    ...builtin.filter((t) => !t.available).map(builtinRow),
    ...grantTools.filter((t) => !t.available).map(grantRow),
  ];
  function grant(name: string) {
    if (!builtinGrant) return;
    setGrantError("");
    setGrantNote("");
    builtinGrant
      .grant(name)
      .then(() => {
        setGrantNote(`${name} granted`);
        headingRef.current?.focus();
      })
      .catch((err: unknown) => setGrantError(`Grant failed: ${builtinGrantErrorText(err)}`));
  }

  return (
    <section style={{ marginTop: "var(--space-5)" }} data-testid="agent-tools-section">
      <div className="section-head">
        <h2 ref={headingRef} tabIndex={-1}>
          Effective tools
        </h2>
        <span className="entity-meta">{available.length} available</span>
      </div>
      <output className={grantNote ? "notice" : undefined} aria-live="polite" data-testid="agent-tools-note">
        {grantNote}
      </output>
      <p className="field-hint">
        What this agent&apos;s runtime gets, per platform policy and this agent&apos;s grants.
      </p>
      {available.length === 0 ? (
        <p className="field-hint">No tools are available to this agent.</p>
      ) : (
        <ToolRows rows={available} showReason={false} />
      )}
      {grantError ? (
        <div className="notice error" role="alert" style={{ marginTop: "var(--space-3)" }}>
          {grantError}{" "}
          <button type="button" className="btn btn-sm" onClick={() => setGrantError("")}>
            Dismiss
          </button>
        </div>
      ) : null}
      {unavailable.length > 0 ? (
        <Collapsible id="agent-tools-unavailable" title={`Not available to this agent (${unavailable.length})`}>
          <ToolRows rows={unavailable} showReason action={builtinGrant} onGrant={grant} />
        </Collapsible>
      ) : null}
    </section>
  );
}
