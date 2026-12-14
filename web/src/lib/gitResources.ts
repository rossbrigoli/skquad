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
  // ADR-0025: refs whose push needs owner approval (S-420 PR 3: edited
  // in the form, same glob grammar as push_refs_allow).
  push_refs_confirm?: string[];
  rate_per_min?: number;
};

// gitReposAllowText renders a stored repos_allow list as the form's
// textarea text. buildGitCeiling compares against the same text to tell
// an untouched list from an edited one.
export function gitReposAllowText(value: unknown): string {
  return Array.isArray(value) ? value.filter((v): v is string => typeof v === "string").join(", ") : "";
}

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
  // ADR-0025: ref patterns whose push waits for the owner's approval.
  pushRefsConfirm: string;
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
    pushRefsConfirm: "",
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
  const confirmError = validatePushRefsConfirm(form.pushRefsConfirm);
  if (confirmError) return confirmError;
  try {
    optionalInt(form.ratePerMin);
  } catch (err) {
    return err instanceof Error ? err.message : "invalid numeric bound";
  }
  const meteringError = validateMeteringFields({ metered: form.metered, pricePerCall: form.pricePerCall });
  if (meteringError) return meteringError;
  return null;
}

// GitResourceBase is the stored resource an edit starts from: only the
// policy ceiling is read (ADR-0025 PR 0).
export type GitResourceBase = { readonly policy_ceiling?: unknown };

// buildGitCeiling folds the form into a ceiling. On edit it starts from
// the stored ceiling, so every key the form does not edit (for example
// push_refs_allow, or a key added later) survives: PATCH replaces the
// ceiling whole. Keys the form owns always come from the form; a blank
// (or, in the preview, invalid) rate removes rate_per_min.
//
// repos_allow: when the textarea still holds exactly the stored list's
// text, the stored array is sent as is. Re-splitting it would turn a
// stored entry that contains a comma (the CP accepts any non-empty
// string) into several patterns and widen the ceiling on an unchanged
// save.
function buildGitCeiling(
  form: GitResourceForm,
  existing: GitResourceBase | null,
  rate: number | undefined,
): Record<string, unknown> {
  const stored = existing?.policy_ceiling;
  const base =
    stored && typeof stored === "object" && !Array.isArray(stored) ? { ...(stored as Record<string, unknown>) } : {};
  const ceiling: Record<string, unknown> = {
    ...base,
    repos_allow: keptOrSplit(base.repos_allow, form.reposAllow),
    allow_push: form.allowPush,
  };
  const confirm = keptOrSplit(base.push_refs_confirm, form.pushRefsConfirm);
  if (confirm.length === 0) delete ceiling.push_refs_confirm;
  else ceiling.push_refs_confirm = confirm;
  if (rate === undefined) delete ceiling.rate_per_min;
  else ceiling.rate_per_min = rate;
  return ceiling;
}

// keptOrSplit returns the stored list as is when the field still holds
// exactly its text (see buildGitCeiling), and the split field otherwise.
function keptOrSplit(stored: unknown, text: string): string[] {
  const unchanged =
    Array.isArray(stored) &&
    stored.length > 0 &&
    stored.every((v) => typeof v === "string") &&
    gitReposAllowText(stored) === text;
  return unchanged ? [...(stored as string[])] : splitList(text);
}

// ADR-0025 D1: the preset for "protect the default and release
// branches and tags". There is no default-branch token, so both common
// default names are listed.
export const GIT_CONFIRM_PRESET: readonly string[] = [
  "refs/heads/main",
  "refs/heads/master",
  "refs/heads/release/**",
  "refs/tags/**",
];

// withConfirmPreset adds the preset patterns the field does not hold yet,
// keeping the ones it has (in order).
export function withConfirmPreset(text: string): string {
  const current = splitList(text);
  const added = GIT_CONFIRM_PRESET.filter((p) => !current.includes(p));
  return [...current, ...added].join(", ");
}

// Limits from the control plane's push_refs_confirm validation
// (ADR-0025 D1); the control plane checks the full grammar on save.
const MAX_CONFIRM_PATTERNS = 32;
const MAX_CONFIRM_PATTERN_BYTES = 256;

// validatePushRefsConfirm catches the common mistakes before the save:
// a bare branch name, too many patterns, an over-long pattern.
export function validatePushRefsConfirm(text: string): string | null {
  const patterns = splitList(text);
  if (patterns.length > MAX_CONFIRM_PATTERNS) {
    return `At most ${MAX_CONFIRM_PATTERNS} approval patterns are allowed`;
  }
  for (const p of patterns) {
    if (!p.startsWith("refs/")) {
      return `Approval pattern "${p}" must be a full ref, for example refs/heads/${p.replace(/^\/+/, "")}`;
    }
    if (new TextEncoder().encode(p).length > MAX_CONFIRM_PATTERN_BYTES) {
      return `Approval pattern "${p.slice(0, 40)}…" is longer than ${MAX_CONFIRM_PATTERN_BYTES} bytes`;
    }
  }
  return null;
}

// refGlobMatch mirrors the gateway's git globMatch
// (tool-gateway/internal/drivers/git/policy.go): a trailing "**" matches
// one or more characters after its literal prefix; otherwise "*" matches
// within one path segment and the segment counts must agree.
export function refGlobMatch(pattern: string, ref: string): boolean {
  const p = pattern.trim();
  if (p === ref) return true;
  if (p.endsWith("**")) {
    const prefix = p.slice(0, -2);
    return ref.startsWith(prefix) && ref.length > prefix.length;
  }
  if (!p.includes("*")) return false;
  const psegs = p.split("/");
  const rsegs = ref.split("/");
  if (psegs.length !== rsegs.length) return false;
  return psegs.every((seg, i) => starSegmentMatch(seg, rsegs[i]));
}

function starSegmentMatch(pattern: string, seg: string): boolean {
  if (!pattern.includes("*")) return pattern === seg;
  const star = pattern.indexOf("*");
  const head = pattern.slice(0, star);
  const tail = pattern.slice(star + 1);
  return seg.startsWith(head) && seg.endsWith(tail) && seg.length >= head.length + tail.length;
}

// A task's finalize step pushes skquad/<agent>/<task> (ADR-0025 D5).
const AGENT_BRANCH_SAMPLE = "refs/heads/skquad/agent/task";

// confirmCoversAgentBranches reports whether a pattern would hold the
// pushes agents make when they finish a task; the form warns then.
export function confirmCoversAgentBranches(text: string): boolean {
  return splitList(text).some((p) => refGlobMatch(p, AGENT_BRANCH_SAMPLE));
}

// gitCeilingPreview is the one-line summary of the ceiling a save would
// send. Unlike buildGitResourcePayload it never throws: it runs on every
// render, and a half-typed rate ("abc", "0") must not take the modal
// down. An invalid rate shows as such; validateGitForm reports it on
// submit.
export function gitCeilingPreview(form: GitResourceForm, existing: GitResourceBase | null = null): string {
  let rate: number | undefined;
  let rateInvalid = false;
  try {
    rate = optionalInt(form.ratePerMin);
  } catch {
    rateInvalid = true;
  }
  return gitCeilingSummary(buildGitCeiling(form, existing, rate) as GitCeiling, { rateInvalid });
}

// buildGitResourcePayload builds the CP create/patch body for a git
// resource. `includeAuth` is false on edit when no secret was re-entered
// (patch then leaves the stored Secret untouched). `existing` is the
// stored resource on edit and null (or omitted) on create. On edit the
// body keeps the stored ceiling keys the form does not edit and omits
// risk_tier and egress_class, so PATCH leaves them as stored. Create
// sends the defaults (medium, public).
export function buildGitResourcePayload(
  form: GitResourceForm,
  includeAuth: boolean,
  existing: GitResourceBase | null = null,
): Record<string, unknown> {
  const endpointConfig: GitEndpointConfig = { base_url: form.baseUrl.trim() };

  const payload: Record<string, unknown> = {
    name: form.name.trim(),
    description: form.description.trim(),
    endpoint_config: endpointConfig,
    policy_ceiling: buildGitCeiling(form, existing, optionalInt(form.ratePerMin)),
    ...meteringPayload({ metered: form.metered, pricePerCall: form.pricePerCall }),
  };
  if (existing === null) {
    payload.risk_tier = "medium";
    payload.egress_class = "public";
  }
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
// for read-only panels (mirrors restCeilingSummary). `rateInvalid` is
// set by the edit preview when the typed rate does not parse.
export function gitCeilingSummary(ceiling: GitCeiling | undefined, opts: { rateInvalid?: boolean } = {}): string {
  const c = ceiling ?? {};
  const bits: string[] = [];
  bits.push(`repos: ${(c.repos_allow ?? []).join(", ") || "none (default-deny)"}`);
  bits.push(c.allow_push ? "push: allowed" : "push: read-only");
  const pushRefs = Array.isArray(c.push_refs_allow) ? c.push_refs_allow : [];
  if (pushRefs.length > 0) bits.push(`push refs: ${pushRefs.join(", ")}`);
  const confirmRefs = Array.isArray(c.push_refs_confirm) ? c.push_refs_confirm : [];
  if (confirmRefs.length > 0) bits.push(`approval for: ${confirmRefs.join(", ")}`);
  if (opts.rateInvalid) bits.push("rate: invalid");
  else bits.push(c.rate_per_min ? `≤ ${c.rate_per_min}/min` : "no rate limit");
  return bits.join(" · ");
}
