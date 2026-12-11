// TG-4b (S-244-series): BYO git resource registration helpers.
//
// Mirrors the control-plane git contract (validate.go GitConfigKeys /
// GitCeilingKeys + rest_credentials.go custody): the endpoint_config is
// just a base URL (e.g. https://github.com), the policy ceiling is
// {repos_allow, allow_push, rate_per_min}, and custody is ALWAYS a
// bearer token (GitHub fine-grained PAT / App installation token) sent
// write-only in the `auth` payload — never re-displayed.
//
// Unlike REST there are no method/path allowlists: the repo allowlist IS
// the surface. repos_allow is required and non-empty (default-deny).

import { splitList } from "./restResources";

// GIT_AUTH_FIELDS mirrors the fixed bearer custody: one secret field.
export const GIT_AUTH_FIELDS: readonly { field: string; label: string; secret: boolean }[] = [
  { field: "token", label: "Access token (PAT / installation token)", secret: true },
];

export type GitEndpointConfig = {
  base_url: string;
};

export type GitCeiling = {
  repos_allow?: string[];
  allow_push?: boolean;
  // S-356: ref-level push policy (glob patterns on git refs). Lives on
  // the ceiling AND may be narrowed per grant; the tool-gateway enforces
  // it against the command section of every receive-pack.
  push_refs_allow?: string[];
  rate_per_min?: number;
};

// S-356: grant-level git constraints — a NARROWING subset of the ceiling
// (control-plane egresspolicy.ValidateGrant rejects anything wider).
// Absent keys mean "inherit the ceiling"; allow_push must be explicitly
// true for the agent to push at all (both ceiling AND grant must allow).
export type GitGrantConstraints = {
  allow_push?: boolean;
  push_refs_allow?: string[];
};

// gitGrantConstraintsLabel renders a git grant's constraints for the
// grants list. Returns "" when the grant carries no constraints (the
// caller hides the label then).
export function gitGrantConstraintsLabel(constraints: unknown): string {
  if (!constraints || typeof constraints !== "object" || Array.isArray(constraints)) return "";
  const c = constraints as Record<string, unknown>;
  const bits: string[] = [];
  if (c.allow_push === true) {
    const refs = Array.isArray(c.push_refs_allow) ? (c.push_refs_allow as string[]) : [];
    bits.push(refs.length > 0 ? `push allowed (refs: ${refs.join(", ")})` : "push allowed");
  } else if (c.allow_push === false) {
    bits.push("push blocked");
  }
  return bits.join(" · ");
}

// buildGitGrantConstraints folds the GrantModal's git controls into the
// payload. Returns undefined when nothing was set — an empty constraints
// object must NOT be sent, it would overwrite narrowing semantics with
// a redundant (though equivalent) explicit-empty grant.
export function buildGitGrantConstraints(allowPush: boolean, pushRefsAllow: string): GitGrantConstraints | undefined {
  const out: GitGrantConstraints = {};
  if (allowPush) out.allow_push = true;
  const refs = splitList(pushRefsAllow);
  if (refs.length > 0) out.push_refs_allow = refs;
  return Object.keys(out).length > 0 ? out : undefined;
}

import { meteringPayload, validateMeteringFields } from "./meteringFields";

export type GitResourceForm = {
  name: string;
  description: string;
  baseUrl: string;
  reposAllow: string;
  allowPush: boolean;
  ratePerMin: string;
  // S-269: optional per-resource metering (see lib/meteringFields).
  metered: boolean;
  pricePerCall: string;
  secrets: Record<string, string>;
};

export function emptyGitForm(): GitResourceForm {
  return {
    name: "",
    description: "",
    baseUrl: "",
    reposAllow: "",
    allowPush: false,
    ratePerMin: "",
    metered: false,
    pricePerCall: "",
    secrets: {},
  };
}

function optionalInt(value: string): number | undefined {
  const trimmed = value.trim();
  if (trimmed === "") return undefined;
  const n = Number(trimmed);
  if (!Number.isInteger(n) || n <= 0) throw new Error(`"${trimmed}" is not a positive integer`);
  return n;
}

// checkBaseUrl returns an error message when the raw value is not an
// absolute http(s) URL, or null when it parses.
function checkBaseUrl(raw: string): string | null {
  let parsed: URL;
  try {
    parsed = new URL(raw.trim());
  } catch {
    return "Base URL must be an absolute http(s) URL";
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "http:") return "Base URL must be http(s)";
  return null;
}

// validateGitForm returns a human-readable error or null. Mirrors the
// control-plane validation: absolute http(s) base URL, non-empty
// repos_allow (required, default-deny), positive-integer rate. The
// bearer token is required unless `requireToken` is false (edit with no
// rotation — the patch then leaves the stored Secret untouched).
export function validateGitForm(form: GitResourceForm, requireToken = true): string | null {
  if (form.name.trim() === "") return "Name is required";
  if (form.baseUrl.trim() === "") return "Base URL is required";
  const baseErr = checkBaseUrl(form.baseUrl);
  if (baseErr) return baseErr;
  if (splitList(form.reposAllow).length === 0)
    return "At least one repo pattern is required (e.g. myorg/*, myorg/app) — default-deny";
  if (requireToken) {
    for (const f of GIT_AUTH_FIELDS) {
      if ((form.secrets[f.field] ?? "").trim() === "") return `${f.label} is required`;
    }
  }
  try {
    optionalInt(form.ratePerMin);
  } catch (err) {
    return err instanceof Error ? err.message : "invalid numeric bound";
  }
  const meteringError = validateMeteringFields({ metered: form.metered, pricePerCall: form.pricePerCall });
  if (meteringError) return meteringError;
  return null;
}

// buildGitResourcePayload builds the CP create/patch body for a git
// resource. `includeAuth` is false on edit when no secret was re-entered
// (patch then leaves the stored Secret untouched).
export function buildGitResourcePayload(form: GitResourceForm, includeAuth: boolean): Record<string, unknown> {
  const endpointConfig: GitEndpointConfig = { base_url: form.baseUrl.trim() };

  const ceiling: GitCeiling = {
    repos_allow: splitList(form.reposAllow),
    allow_push: form.allowPush,
  };
  const rate = optionalInt(form.ratePerMin);
  if (rate !== undefined) ceiling.rate_per_min = rate;

  const payload: Record<string, unknown> = {
    name: form.name.trim(),
    description: form.description.trim(),
    endpoint_config: endpointConfig,
    policy_ceiling: ceiling,
    risk_tier: "medium",
    egress_class: "public",
    ...meteringPayload({ metered: form.metered, pricePerCall: form.pricePerCall }),
  };
  if (includeAuth) {
    const auth: Record<string, string> = {};
    for (const f of GIT_AUTH_FIELDS) {
      const v = (form.secrets[f.field] ?? "").trim();
      if (v !== "") auth[f.field] = v;
    }
    payload.auth = auth;
  }
  return payload;
}

// gitCeilingSummary renders a one-line human summary of a git ceiling
// for read-only panels (mirrors restCeilingSummary).
export function gitCeilingSummary(ceiling: GitCeiling | undefined): string {
  const c = ceiling ?? {};
  const bits: string[] = [];
  bits.push(`repos: ${(c.repos_allow ?? []).join(", ") || "none (default-deny)"}`);
  bits.push(c.allow_push ? "push: allowed" : "push: read-only");
  bits.push(c.rate_per_min ? `≤ ${c.rate_per_min}/min` : "no rate limit");
  return bits.join(" · ");
}
