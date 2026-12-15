"use client";

// S-426: Settings > Permissions. One page for the two approval surfaces
// that used to be separate tabs (TG-8 slice D):
//
//   - Access requests: an agent asks to use a resource. Owners decide on
//     their own resources (GET /grant-requests?mine=owner); platform
//     admins also co-sign high-risk ones (?mine=admin). Both queues merge
//     into one list, "Waiting" first, with the decision buttons the caller
//     is allowed (approve-owner for pending_owner, approve-admin for
//     pending_admin and admins only) and a deny reason.
//   - Standing grants: "approve this and future" pre-authorizations of
//     one tool for one agent until they expire (GET /standing-grants, the
//     server scopes the list). Revoking is a soft delete, effective within
//     the gateway's 30 s cache.
//
// Everything shows names, not ids: agents and resources from GET
// /dashboard, people from GET /users (admins) or "you".

import { useMemo, useState } from "react";
import type { AdminUser } from "../lib/aimodels";
import { useAuth } from "../lib/auth";
import type { DashboardPayload } from "../lib/dashboard";
import { formatRelativeTime, plural } from "../lib/format";
import { approveGrantAdmin, approveGrantOwner, denyGrantRequest, revokeStandingGrant } from "../lib/grantsApi";
import {
  countFindingsBySeverity,
  findingSeverityClass,
  standingGrantStatus,
  summarizeScope,
  type GrantRequest,
  type StandingGrant,
} from "../lib/grantsWorkflow";
import { useApi } from "../lib/useApi";
import { Loading } from "./Loading";
import { ConfirmDialog } from "./ConfirmDialog";
import { EmptyState } from "./EmptyState";
import { GrantRequestModal, StandingGrantModal } from "./GrantForms";
import { MetricTile } from "./MetricTile";

const POLL_MS = 30_000;
const SOON_DAYS = 14;
const DAY_MS = 24 * 3600 * 1000;

const GRANT_STATUS_LABEL = { live: "Active", expired: "Expired", revoked: "Revoked" } as const;

const REQUEST_STATE: Record<GrantRequest["state"], { label: string; tone: string }> = {
  pending_owner: { label: "Waiting for owner", tone: "waiting" },
  pending_admin: { label: "Waiting for admin", tone: "waiting" },
  approved: { label: "Approved", tone: "live" },
  denied: { label: "Denied", tone: "revoked" },
};

type RequestView = "waiting" | "decided" | "all";
type GrantView = "active" | "ended" | "all";

type Names = {
  readonly agent: (id: string | undefined) => string;
  readonly resource: (id: string) => string;
  readonly person: (id: string) => string;
};

function useNames(meId: string | undefined, isAdmin: boolean): Names {
  const dashboard = useApi<DashboardPayload>("/dashboard", 60_000);
  const users = useApi<AdminUser[]>(isAdmin ? "/users" : "", 60_000);
  return useMemo(() => {
    const agents = new Map<string, string>();
    for (const sq of dashboard.data?.squads ?? []) for (const a of sq.agents ?? []) agents.set(a.id, a.name);
    const resources = new Map((dashboard.data?.resources ?? []).map((r) => [r.id, r.name]));
    const people = new Map((users.data ?? []).map((u) => [u.id, u.name || u.email]));
    return {
      agent: (id) => (id ? (agents.get(id) ?? "Unknown agent") : "Whole squad"),
      resource: (id) => resources.get(id) ?? "Unknown resource",
      person: (id) => (id && id === meId ? "you" : (people.get(id) ?? "another user")),
    };
  }, [dashboard.data, users.data, meId]);
}

function isWaiting(r: GrantRequest): boolean {
  return r.state === "pending_owner" || r.state === "pending_admin";
}

// canDecide: owners (and admins) decide pending_owner; only admins co-sign
// pending_admin.
function canDecide(r: GrantRequest, isAdmin: boolean): boolean {
  return r.state === "pending_owner" || (r.state === "pending_admin" && isAdmin);
}

// expiryLabel: "in 9 days", "today", or "ended 3 days ago".
function expiryLabel(iso: string, now: Date): { text: string; soon: boolean } {
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return { text: "—", soon: false };
  const days = Math.ceil((t - now.getTime()) / DAY_MS);
  if (days < 0) return { text: `ended ${formatRelativeTime(iso)}`, soon: false };
  if (days === 0) return { text: "today", soon: true };
  return { text: `in ${plural(days, "day")}`, soon: days <= SOON_DAYS };
}

function Segmented<T extends string>({
  label,
  value,
  options,
  onChange,
}: {
  readonly label: string;
  readonly value: T;
  readonly options: readonly { id: T; label: string; count: number }[];
  readonly onChange: (v: T) => void;
}) {
  return (
    <fieldset className="segmented" aria-label={label}>
      {options.map((o) => (
        <button
          key={o.id}
          type="button"
          className={value === o.id ? "segmented-btn active" : "segmented-btn"}
          aria-pressed={value === o.id}
          onClick={() => onChange(o.id)}
        >
          {o.label} <span className="mono">{o.count}</span>
        </button>
      ))}
    </fieldset>
  );
}

function RequestDetail({ request }: { readonly request: GrantRequest }) {
  const scope = summarizeScope(request.requested_scope);
  return (
    <div className="perm-detail">
      <div>
        <span className="perm-detail-label">Checks</span>
        {request.findings && request.findings.length > 0 ? (
          <ul className="perm-findings" aria-label="Linter findings">
            {request.findings.map((f, i) => (
              <li key={`${f.code}-${i}`} className={findingSeverityClass(f.severity)}>
                <strong>{f.severity === "block" ? "Blocks" : "Warning"}</strong> {f.detail}
              </li>
            ))}
          </ul>
        ) : (
          <p className="perm-detail-text">No issues found.</p>
        )}
      </div>
      <div>
        <span className="perm-detail-label">Requested scope</span>
        {scope.length > 0 ? (
          <dl className="perm-scope">
            {scope.map((row) => (
              <div key={row.label}>
                <dt>{row.label}</dt>
                <dd>{row.value}</dd>
              </div>
            ))}
          </dl>
        ) : (
          <p className="perm-detail-text">The resource&apos;s default scope.</p>
        )}
      </div>
      {request.denied_reason ? (
        <div>
          <span className="perm-detail-label">Denied because</span>
          <p className="perm-detail-text">{request.denied_reason}</p>
        </div>
      ) : null}
    </div>
  );
}

function RequestRow({
  request,
  names,
  isAdmin,
  busy,
  onApprove,
  onDeny,
}: {
  readonly request: GrantRequest;
  readonly names: Names;
  readonly isAdmin: boolean;
  readonly busy: boolean;
  readonly onApprove: () => void;
  readonly onDeny: (reason: string) => void;
}) {
  const [open, setOpen] = useState(false);
  const [denying, setDenying] = useState(false);
  const [reason, setReason] = useState("");
  const meta = REQUEST_STATE[request.state] ?? { label: String(request.state), tone: "waiting" };
  const counts = countFindingsBySeverity(request.findings);
  const decide = canDecide(request, isAdmin);
  const agent = names.agent(request.agent_id);
  const resource = names.resource(request.resource_id);
  return (
    <li className={counts.block > 0 ? "perm-row is-blocked" : "perm-row"}>
      <div className="perm-row-main">
        <button type="button" className="perm-row-toggle" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
          <span className="perm-row-title">
            <strong>{agent}</strong>
            <span className="perm-arrow" aria-hidden="true">
              →
            </span>
            <strong>{resource}</strong>
          </span>
          <span className="perm-row-meta">
            Requested by {names.person(request.requester_user_id)} · {formatRelativeTime(request.created_at)} ·{" "}
            {request.tier} risk
            {counts.block > 0 ? <span className="perm-flag is-block">{plural(counts.block, "blocking issue")}</span> : null}
            {counts.warn > 0 ? <span className="perm-flag is-warn">{plural(counts.warn, "warning")}</span> : null}
          </span>
        </button>
        <span className={`perm-status is-${meta.tone}`}>{meta.label}</span>
        {decide ? (
          <span className="perm-row-actions">
            <button type="button" className="btn btn-sm btn-primary" disabled={busy} onClick={onApprove}>
              {request.state === "pending_admin" ? "Co-sign" : "Approve"}
            </button>
            <button
              type="button"
              className="btn btn-sm btn-danger"
              disabled={busy}
              onClick={() => {
                setDenying(true);
                setOpen(true);
              }}
            >
              Deny
            </button>
          </span>
        ) : null}
      </div>
      {open ? <RequestDetail request={request} /> : null}
      {denying ? (
        <form
          className="perm-deny"
          onSubmit={(e) => {
            e.preventDefault();
            onDeny(reason.trim() || "denied");
          }}
        >
          <label className="field">
            <span>Reason (the requester sees it)</span>
            <input value={reason} onChange={(e) => setReason(e.target.value)} aria-label="Denial reason" autoFocus />
          </label>
          <button type="submit" className="btn btn-sm btn-danger" disabled={busy}>
            Deny request
          </button>
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setDenying(false)}>
            Cancel
          </button>
        </form>
      ) : null}
    </li>
  );
}

function RequestsSection({
  requests,
  names,
  isAdmin,
  loading,
  onChanged,
  onError,
}: {
  readonly requests: readonly GrantRequest[];
  readonly names: Names;
  readonly isAdmin: boolean;
  readonly loading: boolean;
  readonly onChanged: () => void;
  readonly onError: (msg: string) => void;
}) {
  const { token } = useAuth();
  const [view, setView] = useState<RequestView>("waiting");
  const [busy, setBusy] = useState(false);
  const waiting = requests.filter(isWaiting);
  const shown = requests.filter((r) => view === "all" || (view === "waiting") === isWaiting(r));

  const act = async (action: () => Promise<unknown>) => {
    if (busy) return;
    setBusy(true);
    try {
      await action();
      onChanged();
    } catch (err) {
      onError(err instanceof Error ? err.message : "the decision failed");
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="perm-section" aria-labelledby="perm-requests-title">
      <div className="perm-section-head">
        <div>
          <h3 id="perm-requests-title">Access requests</h3>
          <p>Agents asking to use a resource. Expand one to see the checks and the scope it asks for.</p>
        </div>
        {busy && <Loading>Saving decision…</Loading>}
        <Segmented
          label="Requests to show"
          value={view}
          onChange={setView}
          options={[
            { id: "waiting", label: "Waiting", count: waiting.length },
            { id: "decided", label: "Decided", count: requests.length - waiting.length },
            { id: "all", label: "All", count: requests.length },
          ]}
        />
      </div>
      {loading && !shown.length ? (
        <Loading>Loading access requests…</Loading>
      ) : shown.length === 0 ? (
        <EmptyState
          title={view === "waiting" ? "Nothing waiting for a decision" : "No requests here"}
          hint="Requests appear when an agent needs access that someone has to approve."
        />
      ) : (
        <ul className="perm-list">
          {shown.map((r) => (
            <RequestRow
              key={r.id}
              request={r}
              names={names}
              isAdmin={isAdmin}
              busy={busy}
              onApprove={() =>
                void act(() =>
                  r.state === "pending_admin" ? approveGrantAdmin(token, r.id) : approveGrantOwner(token, r.id),
                )
              }
              onDeny={(reason) => void act(() => denyGrantRequest(token, r.id, reason))}
            />
          ))}
        </ul>
      )}
    </section>
  );
}

function GrantsSection({
  grants,
  names,
  loading,
  now,
  onChanged,
  onError,
}: {
  readonly grants: readonly StandingGrant[];
  readonly names: Names;
  readonly loading: boolean;
  readonly now: Date;
  readonly onChanged: () => void;
  readonly onError: (msg: string) => void;
}) {
  const { token } = useAuth();
  const [view, setView] = useState<GrantView>("active");
  const [revoking, setRevoking] = useState<StandingGrant | null>(null);
  const live = grants.filter((g) => standingGrantStatus(g, now) === "live");
  const shown = grants.filter((g) => view === "all" || (view === "active") === (standingGrantStatus(g, now) === "live"));

  return (
    <section className="perm-section" aria-labelledby="perm-grants-title">
      <div className="perm-section-head">
        <div>
          <h3 id="perm-grants-title">Standing grants</h3>
          <p>
            Tools an agent may call without asking each time. They come from &ldquo;Approve this and future&rdquo;
            decisions or are created here; revoking takes effect within 30 seconds.
          </p>
        </div>
        <Segmented
          label="Grants to show"
          value={view}
          onChange={setView}
          options={[
            { id: "active", label: "Active", count: live.length },
            { id: "ended", label: "Ended", count: grants.length - live.length },
            { id: "all", label: "All", count: grants.length },
          ]}
        />
      </div>
      {loading && !shown.length ? (
        <Loading>Loading standing grants…</Loading>
      ) : shown.length === 0 ? (
        <EmptyState
          title={view === "active" ? "No active standing grants" : "No standing grants here"}
          hint="Approving a confirmation with “Approve this and future” creates one."
        />
      ) : (
        <div className="table-frame">
          <table className="data-table perm-table" aria-label="Standing grants">
            <thead>
              <tr>
                <th scope="col">Agent</th>
                <th scope="col">Resource and tool</th>
                <th scope="col">Expires</th>
                <th scope="col">Granted by</th>
                <th scope="col">Status</th>
                <th scope="col">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {shown.map((g) => {
                const status = standingGrantStatus(g, now);
                const exp = expiryLabel(g.expires_at, now);
                return (
                  <tr key={g.id} className={`perm-grant is-${status}`}>
                    <th scope="row">{names.agent(g.agent_id)}</th>
                    <td>
                      <span className="perm-grant-resource">{names.resource(g.resource_id)}</span>
                      <code className="perm-grant-tool">{g.tool}</code>
                    </td>
                    <td className={exp.soon && status === "live" ? "perm-expiry is-soon" : "perm-expiry"} title={g.expires_at}>
                      {status === "revoked" ? "—" : exp.text}
                    </td>
                    <td>{names.person(g.created_by)}</td>
                    <td>
                      <span className={`perm-status is-${status}`}>{GRANT_STATUS_LABEL[status]}</span>
                    </td>
                    <td className="perm-grant-actions">
                      {status === "live" ? (
                        <button type="button" className="btn btn-sm btn-danger" onClick={() => setRevoking(g)}>
                          Revoke
                        </button>
                      ) : null}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {revoking ? (
        <ConfirmDialog
          title="Revoke this standing grant?"
          body={`${names.agent(revoking.agent_id)} will have to ask again before calling ${revoking.tool} on ${names.resource(revoking.resource_id)}.`}
          confirmLabel="Revoke"
          onConfirm={async () => {
            try {
              await revokeStandingGrant(token, revoking.id);
              onChanged();
            } catch (err) {
              onError(err instanceof Error ? err.message : "revoke failed");
            } finally {
              setRevoking(null);
            }
          }}
          onClose={() => setRevoking(null)}
        />
      ) : null}
    </section>
  );
}

export function PermissionsPanel({ isAdmin }: { readonly isAdmin: boolean }) {
  const { user } = useAuth();
  const names = useNames(user?.id, isAdmin);
  const owner = useApi<GrantRequest[]>("/grant-requests?mine=owner", POLL_MS);
  const admin = useApi<GrantRequest[]>(isAdmin ? "/grant-requests?mine=admin" : "", POLL_MS);
  const grants = useApi<StandingGrant[]>("/standing-grants", POLL_MS);
  const [dialog, setDialog] = useState<"request" | "grant" | null>(null);
  const [note, setNote] = useState("");
  const [error, setError] = useState("");
  const now = new Date();

  // One list: both queues, newest first, each request once.
  const requests = useMemo(() => {
    const byId = new Map<string, GrantRequest>();
    for (const r of [...(Array.isArray(owner.data) ? owner.data : []), ...(Array.isArray(admin.data) ? admin.data : [])]) {
      byId.set(r.id, r);
    }
    return [...byId.values()].sort((a, b) => b.created_at.localeCompare(a.created_at));
  }, [owner.data, admin.data]);
  const grantList = Array.isArray(grants.data) ? grants.data : [];
  const forYou = requests.filter((r) => canDecide(r, isAdmin)).length;
  const live = grantList.filter((g) => standingGrantStatus(g, now) === "live");
  const soon = live.filter((g) => expiryLabel(g.expires_at, now).soon).length;

  const refreshRequests = () => {
    setError("");
    owner.refresh();
    admin.refresh();
  };

  return (
    <section className="permissions" aria-labelledby="perm-title">
      <div className="diag-head">
        <div>
          <h2 id="perm-title">Permissions</h2>
          <p>Who may use what: requests waiting for a decision, and the tools agents may call without asking.</p>
        </div>
        <div className="diag-head-actions">
          <button type="button" className="btn" onClick={() => setDialog("request")}>
            Request access
          </button>
          <button type="button" className="btn btn-primary" onClick={() => setDialog("grant")}>
            New standing grant
          </button>
        </div>
      </div>

      {[owner.error, admin.error, grants.error, error].filter(Boolean).map((msg) => (
        <div key={msg} className="notice error" role="alert">
          {msg}
        </div>
      ))}
      {note ? (
        <output className="notice" aria-live="polite">
          {note}
        </output>
      ) : null}

      <div className="metric-grid perm-metrics">
        <MetricTile
          label="Waiting for you"
          value={forYou}
          attention={forYou > 0}
          sub={forYou > 0 ? "requests to decide" : "nothing to decide"}
        />
        <MetricTile label="Active standing grants" value={live.length} sub={plural(grantList.length, "grant") + " in total"} />
        <MetricTile
          label="Expiring soon"
          value={soon}
          attention={soon > 0}
          sub={`within ${SOON_DAYS} days`}
        />
      </div>

      <RequestsSection
        requests={requests}
        names={names}
        isAdmin={isAdmin}
        loading={owner.loading || (isAdmin && admin.loading)}
        onChanged={refreshRequests}
        onError={setError}
      />
      <GrantsSection
        grants={grantList}
        names={names}
        loading={grants.loading}
        now={now}
        onChanged={() => {
          setError("");
          grants.refresh();
        }}
        onError={setError}
      />

      {dialog === "request" ? (
        <GrantRequestModal
          onClose={() => setDialog(null)}
          onCreated={(msg) => {
            setDialog(null);
            setNote(msg);
            refreshRequests();
          }}
        />
      ) : null}
      {dialog === "grant" ? (
        <StandingGrantModal
          onClose={() => setDialog(null)}
          onCreated={(msg) => {
            setDialog(null);
            setNote(msg);
            grants.refresh();
          }}
        />
      ) : null}
    </section>
  );
}
