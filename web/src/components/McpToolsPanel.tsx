"use client";

// S-352 (UI-5): the "MCP tools" section on an MCP resource's detail
// page. Lists the gateway-enumerated tools with their approval state
// (approved / pending review / not allowed), offers admins an
// on-demand "Re-enumerate" action (fresh gateway enumeration + drift
// report) and a selection-based approve action.
//
// State model (see lib/mcpTools.ts): approved = matches
// policy_ceiling.tools_allow; pending = drift.pending (newly
// wildcard-matched tools, denied at call time until approved);
// unapproved = enumerated but off the allowlist. Approve submits the
// checked names as the FULL new tools_allow (the backend replaces the
// ceiling's list wholesale and clears the pending markers).

import { useMemo, useState } from "react";
import type { RegistryResource } from "../lib/api";
import { useAuth } from "../lib/auth";
import {
  approveMcpTools,
  defaultSelection,
  driftPendingFromResource,
  parseMcpSnapshot,
  reEnumerateMcp,
  summarizeOutcome,
  toolState,
  toolsAllowFromCeiling,
  type MCPDriftOutcome,
  type McpToolState,
} from "../lib/mcpTools";
import { StatusChip } from "./StatusChip";

function stateChip(state: McpToolState) {
  const key = state === "approved" ? "done" : state === "pending" ? "in-review" : "blocked";
  const label = state === "approved" ? "Approved" : state === "pending" ? "Pending review" : "Not allowed";
  return <span className={`chip chip-${key}`}>{label}</span>;
}

export function McpToolsPanel({
  resource,
  isAdmin,
  onChanged,
}: {
  readonly resource: RegistryResource;
  readonly isAdmin: boolean;
  readonly onChanged: () => void;
}) {
  const { token } = useAuth();
  const tools = useMemo(() => parseMcpSnapshot(resource.tools_snapshot), [resource.tools_snapshot]);
  const allowEntries = useMemo(() => toolsAllowFromCeiling(resource.policy_ceiling), [resource.policy_ceiling]);
  const pending = useMemo(() => driftPendingFromResource(resource), [resource]);

  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [outcome, setOutcome] = useState<MCPDriftOutcome | null>(null);
  const [note, setNote] = useState("");
  const [selection, setSelection] = useState<Set<string>>(() =>
    defaultSelection(tools, allowEntries, pending),
  );
  // Re-seed the checkboxes whenever the snapshot changes (re-enumerate
  // lands a new tools_hash) so the form always starts from server
  // state; in-progress edits on an unchanged snapshot survive re-renders.
  // Documented React derived-state pattern (adjust during render).
  const snapshotKey = `${resource.tools_hash ?? ""}|${pending.join(",")}`;
  const [seedKey, setSeedKey] = useState(snapshotKey);
  if (snapshotKey !== seedKey) {
    setSeedKey(snapshotKey);
    setSelection(defaultSelection(tools, allowEntries, pending));
  }

  const pendingCount = pending.length;
  const selectedCount = selection.size;

  async function reEnumerate() {
    setBusy(true);
    setError("");
    setOutcome(null);
    setNote("");
    try {
      const result = await reEnumerateMcp(token, resource.id);
      setOutcome(result);
      setNote(result.changed ? "Snapshot updated — review the changes below." : "Tool set unchanged.");
      onChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : "re-enumerate failed");
    } finally {
      setBusy(false);
    }
  }

  async function approve() {
    setBusy(true);
    setError("");
    setOutcome(null);
    setNote("");
    try {
      await approveMcpTools(token, resource.id, [...selection]);
      setNote(`Approved ${selection.size} tool${selection.size === 1 ? "" : "s"}; pending review cleared.`);
      onChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : "approve failed");
    } finally {
      setBusy(false);
    }
  }

  function toggle(name: string) {
    setSelection((prev) => {
      const next = new Set(prev);
      if (next.has(name)) next.delete(name);
      else next.add(name);
      return next;
    });
  }

  return (
    <div className="card" style={{ display: "flex", flexDirection: "column", gap: "var(--space-3)" }}>
      <div className="section-head">
        <h2 style={{ margin: 0 }}>MCP tools</h2>
        <span className="entity-side">
          {pendingCount > 0 ? <StatusChip status="in-review" /> : null}
          {isAdmin ? (
            <button type="button" className="btn btn-sm" disabled={busy} onClick={() => { void reEnumerate(); }}>
              {busy ? "Working…" : "Re-enumerate"}
            </button>
          ) : null}
        </span>
      </div>
      <span className="entity-meta">
        {tools.length} enumerated tool{tools.length === 1 ? "" : "s"}
        {resource.tools_hash ? ` · hash ${resource.tools_hash.slice(0, 12)}…` : ""}
        {resource.tools_enumerated_at ? ` · enumerated ${new Date(resource.tools_enumerated_at).toLocaleString()}` : ""}
        {pendingCount > 0 ? ` · ${pendingCount} pending review (denied until approved)` : ""}
      </span>

      {outcome ? (
        <output className="notice" aria-live="polite">{summarizeOutcome(outcome)}</output>
      ) : null}
      {note ? (
        <output className="notice" aria-live="polite">{note}</output>
      ) : null}
      {error ? (
        <span className="notice error" role="alert">{error}</span>
      ) : null}

      {tools.length === 0 ? (
        <div className="notice">
          No tool snapshot yet. {isAdmin ? "Use Re-enumerate to pull the tool list from the MCP server." : "An admin needs to re-enumerate this server's tools."}
        </div>
      ) : (
        <div className="entity-list">
          {tools.map((t) => {
            const state = toolState(t.name, allowEntries, pending);
            return (
              <div key={t.name} className="entity-row">
                <div className="entity-main">
                  <span className="entity-title mono">{t.name}</span>
                  {t.description ? <span className="entity-meta">{t.description}</span> : null}
                </div>
                <div className="entity-side">
                  {stateChip(state)}
                  {isAdmin ? (
                    <label className="field-checkbox" style={{ marginLeft: 8 }}>
                      <input
                        type="checkbox"
                        aria-label={`Include ${t.name} in approved tools`}
                        checked={selection.has(t.name)}
                        disabled={busy}
                        onChange={() => toggle(t.name)}
                      />
                    </label>
                  ) : null}
                </div>
              </div>
            );
          })}
        </div>
      )}

      {isAdmin && tools.length > 0 ? (
        <div style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <button
            type="button"
            className="btn btn-primary"
            disabled={busy}
            onClick={() => { void approve(); }}
          >
            Approve selected ({selectedCount})
          </button>
          <span className="entity-meta">
            Approval replaces the tool allowlist with the checked tools and clears pending review.
          </span>
        </div>
      ) : !isAdmin ? (
        <div className="notice">
          Read-only: approving MCP tools requires the <strong>platform_admin</strong> role.
        </div>
      ) : null}
    </div>
  );
}
