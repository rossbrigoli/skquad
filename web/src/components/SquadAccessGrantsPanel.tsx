"use client";

// S-350: direct squad access-grants panel. Third grant surface — direct
// grants of squad-level permissions (talk / add_task / ping) to a user or
// agent, as opposed to grant REQUESTS (two-step approval) and STANDING
// grants (tool-call pre-authorization). Backend: POST/GET
// /squads/{id}/access-grants and DELETE /access-grants/{id}
// (control-plane/internal/httpapi/server.go createGrant/listGrants/
// deleteGrant). All three are strictly squad-OWNER only — loadOwnedSquad
// and ensureSquadAccess(ownerOnly=true) reject even platform admins —
// so this panel is gated on ownership, not canManage.
//
// The backend grant carries no expiry and no tool scope (domain.
// AccessGrant: grantee_type/grantee_id/permissions/granted_by/created_at)
// — the UI renders exactly those fields; grants live until revoked.
// Structure mirrors StandingGrantsPanel (list + confirm-gated revoke +
// collapsed create form).

import { useCallback, useState } from "react";
import { Loading } from "./Loading";
import { ConfirmDialog } from "./ConfirmDialog";
import { EmptyState } from "./EmptyState";
import { useAuth } from "../lib/auth";
import { useApi } from "../lib/useApi";
import { createSquadAccessGrant, revokeAccessGrant } from "../lib/grantsApi";
import {
  ACCESS_GRANT_PERMISSIONS,
  parseAccessGrantPermissions,
  type AccessGrant,
} from "../lib/grantsWorkflow";
import type { Agent } from "../lib/api";
import { Select } from "./Select";

function errMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

export function SquadAccessGrantsPanel({
  squadId,
  agents,
}: {
  readonly squadId: string;
  readonly agents: readonly Agent[];
}) {
  const { token, mode } = useAuth();
  // Mirror useApi's auth posture: OIDC mode sends no bearer, token mode does.
  const apiToken = mode === "oidc" ? "" : token;
  const list = useApi<AccessGrant[]>(`/squads/${squadId}/access-grants`);
  const [pendingRevoke, setPendingRevoke] = useState<AccessGrant | null>(null);
  const [error, setError] = useState("");

  const doRevoke = useCallback(async () => {
    if (!pendingRevoke) return;
    try {
      await revokeAccessGrant(apiToken, pendingRevoke.id);
      setError("");
      list.refresh();
    } catch (err) {
      setError(errMessage(err, "revoke failed"));
    } finally {
      setPendingRevoke(null);
    }
  }, [pendingRevoke, apiToken, list]);

  const grants = Array.isArray(list.data) ? list.data : [];

  // Resolve an agent grantee id to its squad-visible name; unknown ids
  // (e.g. an agent from another squad, or a deleted agent) fall back to
  // the raw id — same posture as StandingGrantsPanel showing agent_id.
  const nameFor = (g: AccessGrant): string => {
    if (g.grantee_type === "agent") {
      const agent = agents.find((a) => a.id === g.grantee_id);
      if (agent) return agent.name;
    }
    return g.grantee_id;
  };

  return (
    <section className="access-grants-panel">
      <div className="section-head">
        <h2>Access grants</h2>
      </div>
      <p className="access-grants-intro">
        Direct grants let a user or agent interact with this squad (talk, add tasks).
        They stay in effect until revoked here.
      </p>
      <AccessGrantCreateForm squadId={squadId} agents={agents} onCreated={list.refresh} />
      {list.error ? <div className="notice error">{list.error}</div> : null}
      {error ? <div className="notice error" role="alert">{error}</div> : null}
      {list.loading && !grants.length ? (
        <Loading>Loading access grants…</Loading>
      ) : grants.length === 0 ? (
        <EmptyState
          title="No access grants"
          hint="Grant a squad member or one of your agents direct access with the form above."
        />
      ) : (
        <table className="data-table access-grants-table" aria-label="Access grants">
          <thead>
            <tr>
              <th>Grantee</th>
              <th>Type</th>
              <th>Permissions</th>
              <th>Created</th>
              <th aria-label="Actions" />
            </tr>
          </thead>
          <tbody>
            {grants.map((g) => (
              <tr key={g.id} className="access-grant-row">
                <td title={g.grantee_id}>{nameFor(g)}</td>
                <td>{g.grantee_type}</td>
                <td>
                  {parseAccessGrantPermissions(g.permissions).map((p) => (
                    <span key={p} className="chip chip-done access-grant-perm">
                      {p}
                    </span>
                  ))}
                </td>
                <td>{g.created_at ? g.created_at.slice(0, 10) : "—"}</td>
                <td>
                  <button
                    type="button"
                    className="btn btn-sm btn-danger access-grant-revoke"
                    onClick={() => setPendingRevoke(g)}
                  >
                    Revoke
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {pendingRevoke ? (
        <ConfirmDialog
          title="Revoke access grant"
          body={`Stop ${pendingRevoke.grantee_type} “${nameFor(pendingRevoke)}” from using this squad? Its permissions (${pendingRevoke.permissions || "none"}) are removed immediately.`}
          confirmLabel="Revoke"
          onConfirm={doRevoke}
          onClose={() => setPendingRevoke(null)}
        />
      ) : null}
    </section>
  );
}

// AccessGrantCreateForm is the collapsed "New access grant" form, same
// toggle pattern as GrantForms. Grantee type drives the picker: agents
// come from the squad list the settings page already fetches; users are
// typed by id (no owner-visible user-list endpoint exists).
function AccessGrantCreateForm({
  squadId,
  agents,
  onCreated,
}: {
  readonly squadId: string;
  readonly agents: readonly Agent[];
  readonly onCreated: () => void;
}) {
  const { token, mode } = useAuth();
  const apiToken = mode === "oidc" ? "" : token;
  const [open, setOpen] = useState(false);
  const [granteeType, setGranteeType] = useState<"agent" | "user">("agent");
  const [agentId, setAgentId] = useState("");
  const [userId, setUserId] = useState("");
  const [perms, setPerms] = useState<Record<string, boolean>>({ talk: true });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [done, setDone] = useState("");

  const granteeId = granteeType === "agent" ? agentId : userId.trim();
  const selectedPerms = ACCESS_GRANT_PERMISSIONS.filter((p) => perms[p]);

  const togglePerm = (p: string, on: boolean) => {
    setPerms((prev) => ({ ...prev, [p]: on }));
    setDone("");
  };

  const submit = async () => {
    if (busy) return;
    if (!granteeId) {
      setError(granteeType === "agent" ? "Pick an agent." : "Enter the user id.");
      return;
    }
    if (selectedPerms.length === 0) {
      setError("Pick at least one permission.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const grant = await createSquadAccessGrant(apiToken, squadId, {
        grantee_type: granteeType,
        grantee_id: granteeId,
        permissions: selectedPerms.join(","),
      });
      setDone(`Access granted (${grant.permissions}).`);
      setAgentId("");
      setUserId("");
      onCreated();
    } catch (err) {
      setError(errMessage(err, "grant creation failed"));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="access-grant-create-form">
      <button
        type="button"
        className="btn btn-sm access-grant-form-toggle"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        New access grant
      </button>
      {open ? (
        <div className="grant-create-fields">
          <label className="field">
            <span>Grantee type</span>
            <Select
              value={granteeType}
              onChange={(v) => {
                setGranteeType(v === "user" ? "user" : "agent");
                setDone("");
              }}
              aria-label="Grantee type"
              options={[
                { value: "agent", label: "Agent" },
                { value: "user", label: "User" },
              ]}
            />
          </label>
          {granteeType === "agent" ? (
            <label className="field">
              <span>Agent</span>
              <Select
                value={agentId}
                onChange={(v) => {
                  setAgentId(v);
                  setDone("");
                }}
                aria-label="Grantee agent"
                options={[{ value: "", label: "— choose an agent —" }, ...agents.map((a) => ({ value: a.id, label: a.name }))]}
              />
              {agents.length === 0 ? <span className="field-hint">No agents in this squad yet.</span> : null}
            </label>
          ) : (
            <label className="field">
              <span>User id</span>
              <input
                value={userId}
                onChange={(e) => {
                  setUserId(e.target.value);
                  setDone("");
                }}
                placeholder="user id to grant access to"
                aria-label="Grantee user id"
              />
            </label>
          )}
          <fieldset className="field">
            <legend>Permissions</legend>
            {ACCESS_GRANT_PERMISSIONS.map((p) => (
              <label key={p} style={{ display: "block", cursor: "pointer" }}>
                <input
                  type="checkbox"
                  checked={!!perms[p]}
                  onChange={(e) => togglePerm(p, e.target.checked)}
                  aria-label={`Permission ${p}`}
                />{" "}
                {p}
              </label>
            ))}
          </fieldset>
          {error ? <div className="notice error" role="alert">{error}</div> : null}
          {done ? <output className="notice success">{done}</output> : null}
          <div className="confirmation-action-row">
            <button
              type="button"
              className="btn btn-primary access-grant-create-submit"
              disabled={busy}
              onClick={submit}
            >
              {busy ? <Loading>Granting…</Loading> : "Create access grant"}
            </button>
          </div>
        </div>
      ) : null}
    </div>
  );
}
