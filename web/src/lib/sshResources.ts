// S-349 (Kanbunny UI-2): SSH resource registration helpers.
//
// Mirrors the control-plane ssh contract (TG-10/TG-11,
// docs/tool-gateway.md §6.6–§6.7 + control-plane/internal/egresspolicy/
// validate.go SSHConfigKeys/SSHCeilingKeys): the endpoint_config is
// {ssh_user, port?, known_hosts, auth_mode: "ca"|"static_key"} and the
// policy ceiling is {hosts_allow (REQUIRED, default-deny), hosts_deny?,
// command_allow?, command_deny?, cert_ttl_minutes? (15..60),
// max_concurrent_sessions? (<=16), exec_timeout_seconds? (<=300),
// host_groups?}. known_hosts is mandatory — there is no code path that
// skips host-key verification.
//
// Credential custody: CA mode carries NO secret (the terminal-service
// mints short-lived certs); static_key mode stores a write-only
// `private_key_pem` in the `auth` payload (kind `ssh_key`), never
// re-displayed — same posture as the git bearer token.

import { splitList } from "./restResources";
import { meteringPayload, validateMeteringFields } from "./meteringFields";

// SSH_AUTH_FIELDS is the fixed ssh_key custody shape (restAuthFields
// "ssh_key" in the control-plane): one secret field, write-only.
export const SSH_AUTH_FIELDS: readonly { field: string; label: string; secret: boolean }[] = [
  { field: "private_key_pem", label: "Static private key (PEM)", secret: true },
];

export type SshAuthMode = "ca" | "static_key";

export type SshHostGroup = {
  hosts: string[];
  tier: "low" | "medium" | "high";
};

export type SshEndpointConfig = {
  ssh_user: string;
  port?: number;
  known_hosts: string;
  auth_mode: SshAuthMode;
};

export type SshCeiling = {
  hosts_allow?: string[];
  hosts_deny?: string[];
  command_allow?: string[];
  command_deny?: string[];
  cert_ttl_minutes?: number;
  max_concurrent_sessions?: number;
  exec_timeout_seconds?: number;
  host_groups?: Record<string, SshHostGroup>;
};

export type SshResourceForm = {
  name: string;
  description: string;
  sshUser: string;
  port: string;
  knownHosts: string;
  authMode: SshAuthMode;
  hostsAllow: string;
  hostsDeny: string;
  commandAllow: string;
  commandDeny: string;
  certTtl: string;
  maxSessions: string;
  execTimeout: string;
  hostGroupsJson: string;
  // S-269: optional per-resource metering (see lib/meteringFields).
  metered: boolean;
  pricePerCall: string;
  secrets: Record<string, string>;
};

export function emptySshForm(): SshResourceForm {
  return {
    name: "",
    description: "",
    sshUser: "",
    port: "",
    knownHosts: "",
    authMode: "ca",
    hostsAllow: "",
    hostsDeny: "",
    commandAllow: "",
    commandDeny: "",
    certTtl: "",
    maxSessions: "",
    execTimeout: "",
    hostGroupsJson: "",
    metered: false,
    pricePerCall: "",
    secrets: {},
  };
}

// optionalInt parses a positive integer or returns undefined for "".
function optionalInt(value: string, label: string): number | undefined {
  const trimmed = value.trim();
  if (trimmed === "") return undefined;
  const n = Number(trimmed);
  if (!Number.isInteger(n) || n <= 0) throw new Error(`${label} must be a positive integer`);
  return n;
}

// parseHostGroupsJson parses the host_groups textarea. Shape mirrors
// policy_ceiling.host_groups: { name: { hosts: [...], tier } }.
// Structural validation (tier values, hosts ⊆ hosts_allow) stays
// server-side — this only guards against sending garbage JSON.
export function parseHostGroupsJson(raw: string): Record<string, SshHostGroup> | undefined {
  const trimmed = raw.trim();
  if (trimmed === "") return undefined;
  const parsed = JSON.parse(trimmed) as unknown;
  if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
    throw new Error("host groups must be a JSON object: { group: { hosts: [...], tier } }");
  }
  const out: Record<string, SshHostGroup> = {};
  for (const [name, value] of Object.entries(parsed as Record<string, unknown>)) {
    if (!value || typeof value !== "object" || Array.isArray(value)) {
      throw new Error(`host group "${name}" must be an object { hosts: [...], tier }`);
    }
    const g = value as { hosts?: unknown; tier?: unknown };
    if (!Array.isArray(g.hosts) || g.hosts.length === 0 || !g.hosts.every((h) => typeof h === "string" && h !== "")) {
      throw new Error(`host group "${name}" needs a non-empty hosts array`);
    }
    if (g.tier !== "low" && g.tier !== "medium" && g.tier !== "high") {
      throw new Error(`host group "${name}" needs tier low|medium|high`);
    }
    out[name] = { hosts: g.hosts as string[], tier: g.tier };
  }
  return out;
}

// validateSshForm returns a human-readable error or null. Mirrors the
// control-plane validation: ssh_user and known_hosts required,
// hosts_allow REQUIRED non-empty (default-deny), cert_ttl 15..60,
// max sessions <= 16, exec timeout <= 300. The static key is required
// only for auth_mode=static_key (CA mode carries no secret) and only
// when `requireKey` is true (create, or edit with rotation).
export function validateSshForm(form: SshResourceForm, requireKey = true): string | null {
  return (
    sshRequiredFieldsError(form) ??
    sshBoundsError(form) ??
    sshHostsError(form) ??
    sshStaticKeyError(form, requireKey) ??
    validateMeteringFields({ metered: form.metered, pricePerCall: form.pricePerCall })
  );
}

function sshRequiredFieldsError(form: SshResourceForm): string | null {
  if (form.name.trim() === "") return "Name is required";
  if (form.sshUser.trim() === "") return "SSH user is required";
  if (form.knownHosts.trim() === "") return "known_hosts is required (host-key verification is mandatory)";
  return null;
}

// The numeric bounds; optionalInt throws on a value that is not a
// positive integer.
function sshBoundsError(form: SshResourceForm): string | null {
  try {
    const port = optionalInt(form.port, "Port");
    if (port !== undefined && port > 65535) return "Port must be <= 65535";
    const ttl = optionalInt(form.certTtl, "Cert TTL (minutes)");
    if (ttl !== undefined && (ttl < 15 || ttl > 60)) return "Cert TTL must be between 15 and 60 minutes";
    const sessions = optionalInt(form.maxSessions, "Max concurrent sessions");
    if (sessions !== undefined && sessions > 16) return "Max concurrent sessions must be <= 16";
    const timeout = optionalInt(form.execTimeout, "Exec timeout (seconds)");
    if (timeout !== undefined && timeout > 300) return "Exec timeout must be <= 300 seconds";
  } catch (err) {
    return err instanceof Error ? err.message : "invalid numeric bound";
  }
  return null;
}

function sshHostsError(form: SshResourceForm): string | null {
  if (splitList(form.hostsAllow).length === 0) {
    return "At least one host pattern is required (e.g. prod-web-*) — default-deny";
  }
  try {
    parseHostGroupsJson(form.hostGroupsJson);
  } catch (err) {
    return err instanceof Error ? err.message : "host groups must be valid JSON";
  }
  return null;
}

function sshStaticKeyError(form: SshResourceForm, requireKey: boolean): string | null {
  if (form.authMode !== "static_key" || !requireKey) return null;
  const missing = SSH_AUTH_FIELDS.find((f) => (form.secrets[f.field] ?? "").trim() === "");
  return missing ? `${missing.label} is required for static-key auth` : null;
}

// buildSshResourcePayload builds the CP create/patch body for an ssh
// resource. `includeAuth` is false on edit when no key was re-entered
// (patch then leaves the stored Secret untouched). CA mode never sends
// an auth payload — there is no secret to carry.
export function buildSshResourcePayload(form: SshResourceForm, includeAuth: boolean): Record<string, unknown> {
  const endpointConfig: SshEndpointConfig = {
    ssh_user: form.sshUser.trim(),
    known_hosts: form.knownHosts,
    auth_mode: form.authMode,
  };
  const port = optionalInt(form.port, "Port");
  if (port !== undefined) endpointConfig.port = port;
  const ceiling = buildSshCeiling(form);

  const payload: Record<string, unknown> = {
    name: form.name.trim(),
    description: form.description.trim(),
    endpoint_config: endpointConfig,
    policy_ceiling: ceiling,
    // §6.6: ssh is a high-risk resource — grant = prod owner approval
    // + admin co-sign. Terminal targets are on the internal network.
    risk_tier: "high",
    egress_class: "internal",
    ...meteringPayload({ metered: form.metered, pricePerCall: form.pricePerCall }),
  };
  if (includeAuth && form.authMode === "static_key") {
    const auth = sshAuthPayload(form);
    if (Object.keys(auth).length > 0) payload.auth = auth;
  }
  return payload;
}

// The ssh policy ceiling: hosts_allow always; the rest only when set.
function buildSshCeiling(form: SshResourceForm): SshCeiling {
  const ceiling: SshCeiling = { hosts_allow: splitList(form.hostsAllow) };
  const hostsDeny = splitList(form.hostsDeny);
  if (hostsDeny.length > 0) ceiling.hosts_deny = hostsDeny;
  const cmdAllow = splitList(form.commandAllow);
  if (cmdAllow.length > 0) ceiling.command_allow = cmdAllow;
  const cmdDeny = splitList(form.commandDeny);
  if (cmdDeny.length > 0) ceiling.command_deny = cmdDeny;
  const ttl = optionalInt(form.certTtl, "Cert TTL (minutes)");
  if (ttl !== undefined) ceiling.cert_ttl_minutes = ttl;
  const sessions = optionalInt(form.maxSessions, "Max concurrent sessions");
  if (sessions !== undefined) ceiling.max_concurrent_sessions = sessions;
  const timeout = optionalInt(form.execTimeout, "Exec timeout (seconds)");
  if (timeout !== undefined) ceiling.exec_timeout_seconds = timeout;
  const groups = parseHostGroupsJson(form.hostGroupsJson);
  if (groups !== undefined) ceiling.host_groups = groups;
  return ceiling;
}

// The static-key secret fields that were filled in.
function sshAuthPayload(form: SshResourceForm): Record<string, string> {
  const auth: Record<string, string> = {};
  for (const f of SSH_AUTH_FIELDS) {
    const v = (form.secrets[f.field] ?? "").trim();
    if (v !== "") auth[f.field] = v;
  }
  return auth;
}

// sshCeilingSummary renders a one-line human summary of an ssh ceiling
// for read-only rows (mirrors gitCeilingSummary).
export function sshCeilingSummary(ceiling: SshCeiling | undefined): string {
  const c = ceiling ?? {};
  const bits: string[] = [];
  bits.push(`hosts: ${(c.hosts_allow ?? []).join(", ") || "none (default-deny)"}`);
  if ((c.hosts_deny ?? []).length > 0) bits.push(`deny: ${c.hosts_deny!.join(", ")}`);
  if ((c.command_allow ?? []).length > 0) bits.push(`cmds allow: ${c.command_allow!.join(", ")}`);
  if ((c.command_deny ?? []).length > 0) bits.push(`cmds deny: ${c.command_deny!.join(", ")}`);
  bits.push(c.cert_ttl_minutes ? `cert TTL ${c.cert_ttl_minutes}m` : "cert TTL 15m (default)");
  bits.push(c.exec_timeout_seconds ? `exec ≤ ${c.exec_timeout_seconds}s` : "exec ≤ 60s (default)");
  const groups = Object.keys(c.host_groups ?? {}).length;
  if (groups > 0) bits.push(`${groups} host group${groups === 1 ? "" : "s"}`);
  return bits.join(" · ");
}
