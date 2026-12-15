"use client";

// S-349 (UI-2): BYO ssh resource registration panel.
//
// Mirror of GitResourcePanel/RestResourcePanel for ssh resources
// (TG-10 Terminal-as-a-Service): admin surface for registering
// governed ssh hosts — ssh_user, port, mandatory known_hosts, and
// auth mode. CA mode carries no secret (the terminal-service mints
// short-lived certs); static_key mode stores a write-only PEM
// (kind `ssh_key` custody, never re-displayed). The policy ceiling
// is the host/command surface (default-deny hosts_allow) plus the
// admin-managed host_groups inventory. Grants reuse the agent-page
// grant flow — the ssh_exec / ssh_session_* tools are published by
// the control-plane when a grant exists.

import { useState } from "react";
import { apiPatch, apiPost, type RegistryResource } from "../lib/api";
import { useApi } from "../lib/useApi";
import { meteringFromResource } from "../lib/meteringFields";
import { useAuth } from "../lib/auth";
import { Loading } from "./Loading";
import { DeleteResourceButton } from "./DeleteResourceButton";
import { EmptyState } from "./EmptyState";
import { Modal, ModalForm } from "./Modal";
import { StatusChip } from "./StatusChip";
import type { StatusKey } from "../lib/status";
import {
  SSH_AUTH_FIELDS,
  buildSshResourcePayload,
  emptySshForm,
  sshCeilingSummary,
  validateSshForm,
  type SshCeiling,
  type SshEndpointConfig,
  type SshResourceForm,
} from "../lib/sshResources";
import { Select } from "./Select";

function asObject(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : {};
}

function asNumberOpt(value: unknown): string {
  return typeof value === "number" ? String(value) : "";
}

function lifecycleStatusChip(status: string): StatusKey {
  if (status === "active") return "idle";
  if (status === "deprecated") return "paused";
  return "error";
}

// sshFormFromResource prefills the edit form from a registry row.
// Secret fields are NEVER prefilled — the API never returns them.
export function sshFormFromResource(resource: RegistryResource): SshResourceForm {
  const cfg = asObject(resource.endpoint_config) as Partial<SshEndpointConfig>;
  const ceiling = asObject(resource.policy_ceiling) as SshCeiling;
  const joinList = (v: unknown): string =>
    Array.isArray(v) ? (v as unknown[]).filter((s): s is string => typeof s === "string").join(", ") : "";
  return {
    ...emptySshForm(),
    name: resource.name ?? "",
    description: resource.description ?? "",
    sshUser: cfg.ssh_user ?? "",
    port: asNumberOpt(cfg.port),
    knownHosts: cfg.known_hosts ?? "",
    authMode: cfg.auth_mode === "static_key" ? "static_key" : "ca",
    hostsAllow: joinList(ceiling.hosts_allow),
    hostsDeny: joinList(ceiling.hosts_deny),
    commandAllow: joinList(ceiling.command_allow),
    commandDeny: joinList(ceiling.command_deny),
    certTtl: asNumberOpt(ceiling.cert_ttl_minutes),
    maxSessions: asNumberOpt(ceiling.max_concurrent_sessions),
    execTimeout: asNumberOpt(ceiling.exec_timeout_seconds),
    hostGroupsJson: ceiling.host_groups ? JSON.stringify(ceiling.host_groups, null, 2) : "",
    ...meteringFromResource(resource),
  };
}

export function SshResourcePanel({ isAdmin }: { readonly isAdmin: boolean }) {
  const resources = useApi<RegistryResource[]>("/registry/ssh", 60000);
  const [editing, setEditing] = useState<RegistryResource | null>(null);
  const [creating, setCreating] = useState(false);
  const items = resources.data || [];

  return (
    <section>
      <div className="section-head">
        <h2>SSH hosts (BYO)</h2>
        {isAdmin ? (
          <button type="button" className="btn btn-primary" onClick={() => setCreating(true)}>
            + Register ssh resource
          </button>
        ) : null}
      </div>
      {resources.error ? <div className="notice error">{resources.error}</div> : null}
      {resources.loading && !items.length ? (
        <Loading>Loading SSH resources…</Loading>
      ) : items.length === 0 ? (
        <EmptyState title="No ssh resources registered" hint="Register governed ssh hosts so SRE agents can be granted ssh_exec / interactive sessions via the terminal-service." />
      ) : (
        <div className="entity-list">
          {items.map((r) => {
            const cfg = asObject(r.endpoint_config) as Partial<SshEndpointConfig>;
            const authLabel = cfg.auth_mode === "static_key" ? "static key (write-only)" : "CA certs";
            return (
              <div key={r.id} className="entity-row">
                <div className="entity-main">
                  <span className="entity-title">{r.name}</span>
                  <span className="entity-meta mono">{sshCeilingSummary(asObject(r.policy_ceiling) as SshCeiling)}</span>
                  <span className="entity-meta">
                    user: {String(cfg.ssh_user ?? "—")} · port: {String(cfg.port ?? 22)} · auth: {authLabel}
                  </span>
                </div>
                <div className="entity-side">
                  <StatusChip status={lifecycleStatusChip(r.status)} />
                  {isAdmin ? (
                    <button type="button" className="btn btn-sm" onClick={() => setEditing(r)}>
                      Edit
                    </button>
                  ) : null}
                  {isAdmin ? (
                    <DeleteResourceButton
                      path={`/registry/ssh/${r.id}`}
                      name={r.name}
                      onDeleted={() => resources.refresh()}
                    />
                  ) : null}
                </div>
              </div>
            );
          })}
        </div>
      )}
      {(creating || editing) && (
        <SshResourceModal
          resource={editing}
          onClose={() => {
            setCreating(false);
            setEditing(null);
          }}
          onSaved={() => {
            setCreating(false);
            setEditing(null);
            resources.refresh();
          }}
        />
      )}
    </section>
  );
}

export function SshResourceModal({
  resource,
  onClose,
  onSaved,
}: {
  readonly resource: RegistryResource | null;
  readonly onClose: () => void;
  readonly onSaved: () => void;
}) {
  const { token } = useAuth();
  const [form, setForm] = useState<SshResourceForm>(() => (resource ? sshFormFromResource(resource) : emptySshForm()));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const isEdit = resource !== null;
  const anySecret = Object.values(form.secrets).some((v) => v.trim() !== "");

  // includeAuth: create sends the key only in static_key mode when one
  // was entered; edit only when the user re-entered it (rotate).
  const includeAuth = !isEdit || anySecret;

  function set<K extends keyof SshResourceForm>(key: K, value: SshResourceForm[K]) {
    setForm((f) => ({ ...f, [key]: value }));
  }
  function setSecret(field: string, value: string) {
    setForm((f) => ({ ...f, secrets: { ...f.secrets, [field]: value } }));
  }

  return (
    <Modal title={resource ? `Edit “${resource.name}”` : "Register BYO ssh resource"} onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel={resource ? "Save changes" : "Register"}
        submitDisabled={form.name.trim() === "" || form.sshUser.trim() === ""}
        onCancel={onClose}
        onSubmit={async () => {
          setError("");
          const validation = validateSshForm(form, includeAuth);
          if (validation) {
            setError(validation);
            return;
          }
          setBusy(true);
          try {
            const payload = buildSshResourcePayload(form, includeAuth);
            if (resource) {
              await apiPatch(`/registry/ssh/${resource.id}`, token, payload);
            } else {
              await apiPost(`/registry/ssh`, token, payload);
            }
            onSaved();
          } catch (err) {
            setError(err instanceof Error ? err.message : "save failed");
            setBusy(false);
          }
        }}
      >
        <label className="field">
          <span>Name</span>
          <input value={form.name} onChange={(e) => set("name", e.target.value)} autoFocus />
        </label>
        <label className="field">
          <span>Description</span>
          <textarea value={form.description} onChange={(e) => set("description", e.target.value)} />
        </label>
        <div className="field-row">
          <label className="field">
            <span>SSH user</span>
            <input value={form.sshUser} onChange={(e) => set("sshUser", e.target.value)} placeholder="sre" />
          </label>
          <label className="field">
            <span>Port</span>
            <input value={form.port} onChange={(e) => set("port", e.target.value)} placeholder="22" />
          </label>
        </div>
        <label className="field">
          <span>Known hosts (mandatory — host-key verification is never skipped)</span>
          <textarea
            value={form.knownHosts}
            onChange={(e) => set("knownHosts", e.target.value)}
            placeholder={"prod-web-1 ssh-ed25519 AAAA...\nprod-web-2 ssh-ed25519 AAAA..."}
          />
        </label>
        <label className="field">
          <span>Auth mode</span>
          <Select
            value={form.authMode}
            onChange={(v) => set("authMode", v === "static_key" ? "static_key" : "ca")}
            options={[
              { value: "ca", label: "CA — short-lived certs (no secret stored)" },
              { value: "static_key", label: "Static key — BYO PEM (write-only custody)" },
            ]}
          />
        </label>
        {form.authMode === "static_key"
          ? SSH_AUTH_FIELDS.map((f) => (
              <label className="field" key={f.field}>
                <span>{f.label}</span>
                <input
                  type={f.secret ? "password" : "text"}
                  value={form.secrets[f.field] ?? ""}
                  onChange={(e) => setSecret(f.field, e.target.value)}
                  autoComplete="new-password"
                  placeholder={isEdit ? "write-only — leave blank to keep current" : "stored as a managed K8s Secret, never re-displayed"}
                />
              </label>
            ))
          : null}
        <label className="field">
          <span>Allowed hosts (globs, comma- or newline-separated — default-deny)</span>
          <textarea
            value={form.hostsAllow}
            onChange={(e) => set("hostsAllow", e.target.value)}
            placeholder={"prod-web-*\nprod-db-1"}
          />
        </label>
        <label className="field">
          <span>Denied hosts (optional globs, wins over allow)</span>
          <textarea value={form.hostsDeny} onChange={(e) => set("hostsDeny", e.target.value)} />
        </label>
        <label className="field">
          <span>Command allow (optional globs; when set, commands must match one)</span>
          <textarea value={form.commandAllow} onChange={(e) => set("commandAllow", e.target.value)} placeholder="kubectl get *\njournalctl *" />
        </label>
        <label className="field">
          <span>Command deny (optional globs; deny wins over allow)</span>
          <textarea value={form.commandDeny} onChange={(e) => set("commandDeny", e.target.value)} placeholder="rm -rf *" />
        </label>
        <label className="field">
          <span>Host groups (JSON: {`{ "group": { "hosts": [...], "tier": "low|medium|high" } }`})</span>
          <textarea
            value={form.hostGroupsJson}
            onChange={(e) => set("hostGroupsJson", e.target.value)}
            placeholder={'{ "web": { "hosts": ["prod-web-1"], "tier": "high" } }'}
          />
        </label>
        <div className="field-row">
          <label className="field">
            <span>Cert TTL (min, 15–60)</span>
            <input value={form.certTtl} onChange={(e) => set("certTtl", e.target.value)} placeholder="15" />
          </label>
          <label className="field">
            <span>Max sessions</span>
            <input value={form.maxSessions} onChange={(e) => set("maxSessions", e.target.value)} placeholder="2" />
          </label>
          <label className="field">
            <span>Exec timeout (s, ≤300)</span>
            <input value={form.execTimeout} onChange={(e) => set("execTimeout", e.target.value)} placeholder="60" />
          </label>
        </div>
        <label className="field field-checkbox">
          <input
            type="checkbox"
            checked={form.metered}
            onChange={(e) => set("metered", e.target.checked)}
            aria-label="Meter this resource"
          />
          <span>Meter this resource (billed per call; when off, every call costs 0)</span>
        </label>
        {form.metered ? (
          <label className="field">
            <span>Price per call (USD)</span>
            <input
              type="number"
              min="0"
              step="0.0001"
              value={form.pricePerCall}
              onChange={(e) => set("pricePerCall", e.target.value)}
              placeholder="0.0000"
            />
          </label>
        ) : null}
        <div className="notice">Effective ceiling: {sshCeilingSummary(buildSshResourcePayload(form, false).policy_ceiling as SshCeiling)}</div>
      </ModalForm>
    </Modal>
  );
}
