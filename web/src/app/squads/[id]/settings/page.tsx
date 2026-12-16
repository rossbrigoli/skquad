"use client";

// S-291 (ADR-0016 D8): the Squad Configuration page. First section is
// the Board Policy (reopen cap, self-approve default, leader approval,
// per-agent leader grants — S-297), edited by the squad owner only via
// GET/PUT /squads/{id}/board-policy.
// The page is the designated home for future squad-level knobs.
import { useState } from "react";
import { useParams, useRouter } from "next/navigation";
import { AuthGate } from "../../../../components/AuthGate";
import { AppShell } from "../../../../components/AppShell";
import { ConfirmDialog } from "../../../../components/ConfirmDialog";
import { EmptyState } from "../../../../components/EmptyState";
import { SquadContextSection } from "../../../../components/SquadContextSection";
import { SquadAccessGrantsPanel } from "../../../../components/SquadAccessGrantsPanel";
import { SettingsNav, SettingsSaveBar, SettingsSection, UnitInput, type SettingsNavSection } from "../../../../components/SettingsLayout";
import { useApi } from "../../../../lib/useApi";
import { useAuth } from "../../../../lib/auth";
import { apiDelete, apiGet, apiPut, type Agent, type ApiState, type BoardPolicyResponse, type LeaderGrant, type Squad } from "../../../../lib/api";

// S-304: Danger zone — the squad's destructive delete, at the bottom of
// Settings (moved from the Overview tab). S-416: drawn like the agent
// page's (red heading over a bordered card).
function SquadDangerZone({
  squad,
  token,
  onDeleted,
}: {
  readonly squad: Squad | undefined;
  readonly token: string;
  readonly onDeleted: () => void;
}) {
  const [deleting, setDeleting] = useState(false);
  return (
    <>
      <SettingsSection id="squad-danger" title="Danger zone" danger>
        <div className="settings-card is-danger">
          <div className="settings-row">
            <div className="settings-row-text">
              <span className="settings-row-title">Delete this squad</span>
              <span className="settings-row-hint">
                Removes the squad, its agents, board, tasks, grants and everything the platform runs for it. This cannot be undone.
              </span>
            </div>
            <button type="button" className="btn btn-danger" onClick={() => setDeleting(true)} disabled={!squad}>
              Delete squad
            </button>
          </div>
        </div>
      </SettingsSection>

      {deleting && squad ? (
        <ConfirmDialog
          title={`Delete squad “${squad.name}”?`}
          body="This removes the squad, its agents, board, tasks, grants and everything the platform runs for it. This cannot be undone."
          confirmText={squad.name}
          onConfirm={async () => {
            await apiDelete(`/squads/${squad.id}`, token);
            onDeleted();
          }}
          onClose={() => setDeleting(false)}
        />
      ) : null}
    </>
  );
}

export default function SquadSettingsPage() {
  const params = useParams<{ id: string }>();
  const squadId = String(params?.id ?? "");
  const router = useRouter();
  const { user, token } = useAuth();
  // S-BUGFIX (2026-11-04): platform admins must resolve non-owned squads
  // here. Plain /squads returns only the caller's OWNED squads, so an
  // admin opening a squad they don't own (e.g. Test Squad, owned by
  // another user) saw "Squad not found" even though the AppShell rail
  // lists it. Match the rail/squads-page pattern: admins fetch ?all=true.
  const isAdmin = user?.role === "platform_admin";
  const squads = useApi<Squad[]>(isAdmin ? "/squads?all=true" : "/squads");
  const squad = (squads.data ?? []).find((item) => item.id === squadId);
  // S-BUGFIX (2026-11-04): board policy is manageable by the squad owner
  // OR a platform admin. The old owner-only gate (loadOwnedSquad) left
  // platform admins unable to manage a squad they don't own, which is
  // inconsistent with the S-133 "admins may edit any squad" precedent
  // used by update/delete/agents. Backend mirrored to loadOwnedOrAdminSquad.
  const isOwner = !!squad && !!user && squad.owner_id === user.id;
  const canManage = isOwner || isAdmin;
  const policy = useApi<BoardPolicyResponse>(canManage ? `/squads/${squadId}/board-policy` : "", 0);
  // S-297: the leader-grants table lists the squad's agents (existing
  // endpoint; leader-capable = holds any grant, per ADR-0016 D5).
  const agents = useApi<Agent[]>(canManage ? `/squads/${squadId}/agents` : "", 0);

  return (
    <AuthGate>
      <AppShell>
        {/* S-416: the squad header (name, tabs) comes from AppShell. The
            page is laid out like agent Settings: an index on the left,
            titled sections of cards on the right. */}
        {!squad && !squads.loading ? (
          <EmptyState title="Squad not found" hint="It may have been removed." />
        ) : null}

        {squad ? (
          <div className="settings-layout">
            <SettingsNav sections={squadSettingsSections(canManage, isOwner)} />
            <div className="settings-body">
              <BoardPolicyPanel canManage={canManage} squadId={squadId} policy={policy} agents={agents} />

              {/* S-350: direct squad access grants (talk/add_task/ping to a
                  user or agent). Gated on isOwner, NOT canManage: the backend
                  endpoints are strictly owner-only (loadOwnedSquad rejects
                  even platform admins), unlike board policy (S-304). */}
              {isOwner ? (
                <SettingsSection
                  id="squad-access"
                  title="Access grants"
                  hint="Who may talk to this squad's agents, add tasks or ping them."
                >
                  <div className="settings-card settings-card-pad settings-embedded">
                    <SquadAccessGrantsPanel squadId={squadId} agents={agents.data ?? []} />
                  </div>
                </SettingsSection>
              ) : null}

              {/* T-12: the Squad Context tab was merged into Settings. Its
                  content (mission + squad-context editor, effective-prompt
                  preview, revision history) renders here as a section,
                  gated exactly as the old /squads/<id>/prompt page was —
                  any squad viewer, no owner gate. */}
              <SettingsSection
                id="squad-context"
                title="Squad context"
                hint="The mission and the squad's layer of every agent's prompt."
              >
                <div className="settings-card settings-card-pad settings-embedded">
                  <SquadContextSection squad={squad} onSaved={squads.refresh} />
                </div>
              </SettingsSection>

              <SquadDangerZone squad={squad} token={token} onDeleted={() => router.push("/squads")} />
            </div>
          </div>
        ) : null}
      </AppShell>
    </AuthGate>
  );
}

// Board policy, or why it is hidden: only the owner or a platform admin
// manages it.
function BoardPolicyPanel({
  canManage,
  squadId,
  policy,
  agents,
}: {
  readonly canManage: boolean;
  readonly squadId: string;
  readonly policy: ApiState<BoardPolicyResponse> & { refresh: () => void };
  readonly agents: ApiState<Agent[]>;
}) {
  if (!canManage) {
    return <output className="notice">Only the squad owner can view and edit board policy.</output>;
  }
  return (
    <>
      {policy.error ? (
        <div className="notice error" role="alert">
          {policy.error}
        </div>
      ) : null}
      {policy.data ? (
        // Remount on fresh server state so the form re-initialises
        // from the latest effective values *and* raw leader_grants
        // after each save (S-297: raw carries the grants).
        <BoardPolicyForm
          key={JSON.stringify(policy.data)}
          squadId={squadId}
          policy={policy.data}
          agents={agents.data ?? []}
          agentsError={agents.error}
          onSaved={policy.refresh}
        />
      ) : null}
    </>
  );
}

// Normalise a grants map: drop all-false/empty entries (equivalent to
// no grant per ADR-0016 D5) and coerce booleans, so dirty-comparison
// and PUT payloads are canonical regardless of server-side shape.
function squadSettingsSections(canManage: boolean, isOwner: boolean): SettingsNavSection[] {
  return [
    ...(canManage
      ? [
          { id: "squad-policy", label: "Board policy" },
          { id: "squad-leaders", label: "Leader capabilities" },
        ]
      : []),
    ...(isOwner ? [{ id: "squad-access", label: "Access grants" }] : []),
    { id: "squad-context", label: "Squad context" },
    { id: "squad-danger", label: "Danger zone", danger: true },
  ];
}

function normalizeGrants(grants: Record<string, LeaderGrant> | null | undefined): Record<string, LeaderGrant> {
  const out: Record<string, LeaderGrant> = {};
  for (const [agentId, grant] of Object.entries(grants ?? {})) {
    const canPrioritize = !!grant?.can_prioritize;
    const canAssignOthers = !!grant?.can_assign_others;
    if (canPrioritize || canAssignOthers) out[agentId] = { can_prioritize: canPrioritize, can_assign_others: canAssignOthers };
  }
  return out;
}

// Read-modify-write merge for the whole-document PUT: unknown agent ids
// keep the freshly-fetched values (never clobbered by a stale local
// copy); known squad agents take this form's edited grants.
function mergeGrants(
  freshRaw: Record<string, LeaderGrant> | null | undefined,
  localGrants: Record<string, LeaderGrant>,
  knownAgentIds: Set<string>,
): Record<string, LeaderGrant> {
  const out = normalizeGrants(freshRaw);
  for (const agentId of Object.keys(out)) {
    if (knownAgentIds.has(agentId)) delete out[agentId];
  }
  for (const [agentId, grant] of Object.entries(localGrants)) {
    if (knownAgentIds.has(agentId)) out[agentId] = grant;
  }
  return out;
}

function BoardPolicyForm({
  squadId,
  policy,
  agents,
  agentsError,
  onSaved,
}: {
  readonly squadId: string;
  readonly policy: BoardPolicyResponse;
  readonly agents: Agent[];
  readonly agentsError: string;
  readonly onSaved: () => void;
}) {
  const { token } = useAuth();
  // The form shows the EFFECTIVE values as the current state (ADR-0016
  // D8); saving PUTs the whole document, so every field is always sent.
  const [reopenCap, setReopenCap] = useState(String(policy.effective.reopen_cap_per_day));
  const [unblockCap, setUnblockCap] = useState(String(policy.effective.unblock_cap_per_day));
  const [selfApprove, setSelfApprove] = useState(policy.effective.self_approve_default);
  const [leaderApproval, setLeaderApproval] = useState(policy.effective.leader_approval_allowed);
  // S-297: per-agent leader grants (ADR-0016 D5). Initialised from the
  // RAW document; absent agent = no grant = both toggles off.
  const [grants, setGrants] = useState<Record<string, LeaderGrant>>(
    () => normalizeGrants(policy.raw.leader_grants),
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [savedNote, setSavedNote] = useState("");

  const capInvalid = reopenCap.trim() === "" || !Number.isInteger(Number(reopenCap)) || Number(reopenCap) < 0;
  const unblockCapInvalid = unblockCap.trim() === "" || !Number.isInteger(Number(unblockCap)) || Number(unblockCap) < 0;
  const grantsDirty =
    JSON.stringify(grants) !== JSON.stringify(normalizeGrants(policy.raw.leader_grants));
  // S-416: the save bar counts the changed fields.
  const changes = [
    Number(reopenCap) !== policy.effective.reopen_cap_per_day,
    Number(unblockCap) !== policy.effective.unblock_cap_per_day,
    selfApprove !== policy.effective.self_approve_default,
    leaderApproval !== policy.effective.leader_approval_allowed,
    grantsDirty,
  ].filter(Boolean).length;
  const dirty = changes > 0;

  function discard() {
    setReopenCap(String(policy.effective.reopen_cap_per_day));
    setUnblockCap(String(policy.effective.unblock_cap_per_day));
    setSelfApprove(policy.effective.self_approve_default);
    setLeaderApproval(policy.effective.leader_approval_allowed);
    setGrants(normalizeGrants(policy.raw.leader_grants));
    setError("");
    setSavedNote("");
  }

  function setGrant(agentId: string, key: keyof LeaderGrant, value: boolean) {
    setGrants((prev) => {
      const next: Record<string, LeaderGrant> = { ...prev };
      const current = next[agentId] ?? { can_prioritize: false, can_assign_others: false };
      const updated = { ...current, [key]: value };
      // Drop all-false entries: equivalent to no grant, keeps the
      // stored document tidy (domain treats absent == all-false).
      if (!updated.can_prioritize && !updated.can_assign_others) delete next[agentId];
      else next[agentId] = updated;
      return next;
    });
    setSavedNote("");
  }

  async function save() {
    setBusy(true);
    setError("");
    setSavedNote("");
    try {
      // S-297: the PUT replaces the whole document, so re-fetch it
      // fresh and layer this form's edits on top. Any board_policy key
      // this UI doesn't know about (or that changed since page load)
      // is preserved instead of silently dropped.
      const fresh = await apiGet<BoardPolicyResponse>(`/squads/${squadId}/board-policy`, token);
      await apiPut(`/squads/${squadId}/board-policy`, token, {
        ...(fresh.raw ?? {}),
        reopen_cap_per_day: Number(reopenCap),
        unblock_cap_per_day: Number(unblockCap),
        self_approve_default: selfApprove,
        leader_approval_allowed: leaderApproval,
        // S-294/S-297: this form owns grants for agents listed in the
        // squad table; grants for any other agent id pass through from
        // the freshly-fetched document untouched.
        leader_grants: mergeGrants(fresh.raw?.leader_grants, grants, new Set(agents.map((a) => a.id))),
      });
      setSavedNote("Board policy saved.");
      onSaved();
    } catch (err) {
      setError(err instanceof Error ? err.message : "save failed");
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <SettingsSection
        id="squad-policy"
        title="Board policy"
        hint="How far the squad's agents may move tasks on their own."
      >
        <div className="settings-card">
          <div className="settings-grid cols-2">
            <div className="field">
              <span>Reopen cap</span>
              <UnitInput
                label="Reopen cap per day"
                unit="per day"
                value={reopenCap}
                onChange={(v) => {
                  setReopenCap(v.replace(/\D/g, ""));
                  setSavedNote("");
                }}
                invalid={capInvalid}
              />
              <span className="field-hint">
                Agent reopens per task in a rolling 24h; 0 turns them off. Effective now:{" "}
                {policy.effective.reopen_cap_per_day}.
              </span>
            </div>
            <div className="field">
              <span>Unblock cap</span>
              <UnitInput
                label="Unblock cap per day"
                unit="per day"
                value={unblockCap}
                onChange={(v) => {
                  setUnblockCap(v.replace(/\D/g, ""));
                  setSavedNote("");
                }}
                invalid={unblockCapInvalid}
              />
              <span className="field-hint">
                Agent unblocks per task in a rolling 24h; 0 turns them off. Effective now:{" "}
                {policy.effective.unblock_cap_per_day}.
              </span>
            </div>
          </div>
          <div className="settings-row">
            <div className="settings-row-text">
              <label htmlFor="squad-self-approve" className="settings-row-title">
                Self-approve by default
              </label>
              <span className="settings-row-hint">
                Agents may close straightforward, self-evident tasks to Done. An agent&apos;s own setting wins.
              </span>
            </div>
            <input
              id="squad-self-approve"
              type="checkbox"
              role="switch"
              className="switch-input"
              checked={selfApprove}
              onChange={(e) => {
                setSelfApprove(e.target.checked);
                setSavedNote("");
              }}
            />
          </div>
          <div className="settings-row">
            <div className="settings-row-text">
              <label htmlFor="squad-leader-approval" className="settings-row-title">
                Leader may approve others&apos; tasks
              </label>
              <span className="settings-row-hint">
                Leader agents can move other agents&rsquo; tasks from In review to Done. Off means only people approve.
              </span>
            </div>
            <input
              id="squad-leader-approval"
              type="checkbox"
              role="switch"
              className="switch-input"
              checked={leaderApproval}
              onChange={(e) => {
                setLeaderApproval(e.target.checked);
                setSavedNote("");
              }}
            />
          </div>
        </div>
      </SettingsSection>

      {/* S-297 (ADR-0016 D5): per-agent leader capabilities. A "leader"
          is simply an agent holding at least one grant — the badges below
          reflect that; there is no separate leader designation. */}
      <SettingsSection
        id="squad-leaders"
        title="Leader capabilities"
        hint="Off by default. An agent with at least one capability is a leader."
      >
        <div className="settings-card">
          {agentsError ? (
            <div className="settings-card-notices">
              <div className="notice error">Could not load squad agents: {agentsError}</div>
            </div>
          ) : null}
          {agents.length === 0 && !agentsError ? (
            <p className="settings-empty">No agents in this squad yet.</p>
          ) : null}
          {agents.length > 0 ? (
            <table className="settings-table" aria-label="Leader capabilities per agent">
              <thead>
                <tr>
                  <th scope="col">Agent</th>
                  <th scope="col">Role</th>
                  <th scope="col">
                    <span>Can prioritize</span>
                    <span className="settings-table-hint">Create tasks ready to do</span>
                  </th>
                  <th scope="col">
                    <span>Can assign others</span>
                    <span className="settings-table-hint">Assign tasks to teammates</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {agents.map((agent) => {
                  const grant = grants[agent.id] ?? { can_prioritize: false, can_assign_others: false };
                  const isLeaderCapable = grant.can_prioritize || grant.can_assign_others;
                  return (
                    <tr key={agent.id}>
                      <td>
                        <span className="settings-table-name">{agent.name}</span>
                        {isLeaderCapable ? (
                          <span className="chip chip-running" aria-label={`${agent.name} is leader-capable`}>
                            leader
                          </span>
                        ) : null}
                      </td>
                      <td className="entity-meta">{agent.role ? agent.role : "—"}</td>
                      <td>
                        <input
                          type="checkbox"
                          role="switch"
                          className="switch-input"
                          checked={grant.can_prioritize}
                          onChange={(e) => setGrant(agent.id, "can_prioritize", e.target.checked)}
                          aria-label={`${agent.name} can prioritize`}
                        />
                      </td>
                      <td>
                        <input
                          type="checkbox"
                          role="switch"
                          className="switch-input"
                          checked={grant.can_assign_others}
                          onChange={(e) => setGrant(agent.id, "can_assign_others", e.target.checked)}
                          aria-label={`${agent.name} can assign others`}
                        />
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          ) : null}
        </div>
      </SettingsSection>

      <SettingsSaveBar
        changes={changes}
        savedNote={savedNote}
        blockers={capInvalid || unblockCapInvalid ? ["Caps must be whole numbers of 0 or more."] : []}
        error={error}
        busy={busy}
        saveDisabled={!dirty || busy || capInvalid || unblockCapInvalid}
        onDiscard={discard}
        onSave={() => {
          save().catch(() => undefined);
        }}
        saveLabel="Save board policy"
      />
    </>
  );
}
