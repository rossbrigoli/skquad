// Read-modify-write helpers for an agent's grant set.
//
// PUT /agents/{id}/permissions REPLACES the agent's whole grant set, so
// every write must start from a fresh read of that set, never from a copy
// the page holds: the page's copy is empty while its permissions poll is
// loading or has failed, and stale after another tab or user changed the
// grants. A write built from such a copy silently revokes grants. If the
// fresh read fails, the helpers throw before anything is written.

import { ApiError, apiGetWithETag, apiPut, type AgentPermission } from "./api";
import { canonicalGrantType } from "./grantCategories";

// GrantEntry is one element of the PUT body.
export type GrantEntry = {
  resource_type: string;
  resource_id: string;
  constraints?: unknown;
};

type GrantKey = Pick<GrantEntry, "resource_type" | "resource_id">;

// sameGrant compares two grants by (canonical resource_type, resource_id):
// the CP stores the legacy "api" alias as "rest".
export function sameGrant(a: GrantKey, b: GrantKey): boolean {
  return a.resource_id === b.resource_id && canonicalGrantType(a.resource_type) === canonicalGrantType(b.resource_type);
}

// grantEntry turns a stored grant into a PUT entry, keeping its constraints
// (TG-2) — the PUT replaces the whole set, so drop nothing silently. Empty
// constraints are omitted (full-ceiling inheritance either way).
export function grantEntry(p: Pick<AgentPermission, "resource_type" | "resource_id" | "constraints">): GrantEntry {
  return {
    resource_type: p.resource_type,
    resource_id: p.resource_id,
    ...(p.constraints && typeof p.constraints === "object" && Object.keys(p.constraints).length > 0
      ? { constraints: p.constraints }
      : {}),
  };
}

// withoutGrant is the set to PUT to revoke `target`: every other grant
// with its constraints.
export function withoutGrant(current: readonly AgentPermission[], target: GrantKey): GrantEntry[] {
  return current.filter((p) => !sameGrant(p, target)).map(grantEntry);
}

// GrantAlreadyHeldError: a new grant was asked for a resource the fresh
// read shows the agent already holds (the caller's copy was stale).
// Re-adding it would replace its stored constraints with the new draft (or
// none), silently widening it to the full ceiling, so nothing is written.
export class GrantAlreadyHeldError extends Error {
  constructor() {
    super("this agent already holds this grant; nothing was changed (use Edit to change its constraints)");
    this.name = "GrantAlreadyHeldError";
  }
}

// withAddedGrant is the set to PUT to add `entry`: every current grant with
// its constraints, plus the new one. Throws GrantAlreadyHeldError when the
// fresh set already holds it.
export function withAddedGrant(current: readonly AgentPermission[], entry: GrantEntry): GrantEntry[] {
  if (current.some((p) => sameGrant(p, entry))) throw new GrantAlreadyHeldError();
  return [...current.map(grantEntry), entry];
}

// withEditedGrant is the set to PUT to change `target` in place: the target
// goes through `edit`, every other grant keeps its constraints. Throws when
// the fresh set no longer holds the target (revoked meanwhile, here or
// elsewhere): writing the unchanged set and reporting success would drop
// the user's edit silently.
export function withEditedGrant(
  current: readonly AgentPermission[],
  target: GrantKey,
  edit: (p: AgentPermission) => GrantEntry,
): GrantEntry[] {
  if (!current.some((p) => sameGrant(p, target))) {
    throw new Error("this grant no longer exists (it was revoked meanwhile); nothing was changed");
  }
  return current.map((p) => (sameGrant(p, target) ? edit(p) : grantEntry(p)));
}

function permissionsPath(agentId: string): string {
  return `/agents/${agentId}/permissions`;
}

// GrantSet is a fresh read of the grant set and its version (S-385):
// etag is null when the server sends none (older control planes).
export type GrantSet = { grants: AgentPermission[]; etag: string | null };

// readGrantSet is the fresh read every PUT is built from. ai_provider
// rows are legacy (WP2): the CP rejects them on PUT, so they are dropped
// here as the page drops them. Throws, with "nothing was changed", when
// the read fails or returns something that is not a list.
export async function readGrantSet(agentId: string, token: string): Promise<GrantSet> {
  let fresh: { data: unknown; etag: string | null };
  try {
    fresh = await apiGetWithETag<AgentPermission[]>(permissionsPath(agentId), token);
  } catch (err) {
    const why = err instanceof Error && err.message ? `: ${err.message}` : "";
    throw new Error(`could not load this agent's current grants${why}; nothing was changed`);
  }
  if (!Array.isArray(fresh.data)) throw new Error("could not load this agent's current grants; nothing was changed");
  return {
    grants: (fresh.data as AgentPermission[]).filter((p) => p.resource_type !== "ai_provider"),
    etag: fresh.etag,
  };
}

// readCurrentGrants is readGrantSet without the version.
export async function readCurrentGrants(agentId: string, token: string): Promise<AgentPermission[]> {
  return (await readGrantSet(agentId, token)).grants;
}

// putGrantSet writes the whole grant set. With etag it is a
// compare-and-set: the CP answers 412 when the set changed since that read.
export async function putGrantSet(
  agentId: string,
  token: string,
  next: readonly GrantEntry[],
  etag?: string | null,
): Promise<void> {
  await apiPut(permissionsPath(agentId), token, next, etag ? { headers: { "If-Match": etag } } : undefined);
}

// retryable: the set changed under us (412), or the PUT's outcome is
// unknown (no HTTP answer: network drop, abort). Any other HTTP error is
// final.
function retryable(err: unknown): boolean {
  return err instanceof ApiError ? err.status === 412 : true;
}

// byCodeUnit orders strings by UTF-16 code unit, as a bare .sort() does.
// Not localeCompare: that can call two different strings equal (for
// example a precomposed and a decomposed accent), and sameEntries needs
// equal keys to sort next to each other.
function byCodeUnit(x: string, y: string): number {
  if (x < y) return -1;
  return x > y ? 1 : 0;
}

// sameEntries compares two PUT bodies as sets.
export function sameEntries(a: readonly GrantEntry[], b: readonly GrantEntry[]): boolean {
  const key = (e: GrantEntry) =>
    JSON.stringify([canonicalGrantType(e.resource_type), e.resource_id, e.constraints ?? null]);
  const ka = a.map(key).sort(byCodeUnit);
  const kb = b.map(key).sort(byCodeUnit);
  return ka.length === kb.length && ka.every((k, i) => k === kb[i]);
}

// updateGrantSet is the one read-modify-write for an agent's grants:
// fresh read, compute the next set from it, PUT with If-Match. When the
// set changed meanwhile (412) or the PUT's outcome is unknown, it reads
// again and computes again once, never resending the old body: compute
// sees the write that won (or our own, if it landed) and decides afresh.
// On that retry, a next set equal to the stored one means the change is
// already there, so nothing is written. compute may throw (for example
// GrantAlreadyHeldError); retry tells it this is the second read; onRead
// sees each fresh read, so a caller can show the latest set.
export async function updateGrantSet(
  agentId: string,
  token: string,
  compute: (current: AgentPermission[], retry: boolean) => GrantEntry[],
  onRead?: (current: AgentPermission[]) => void,
): Promise<void> {
  for (let attempt = 0; ; attempt++) {
    const { grants, etag } = await readGrantSet(agentId, token);
    onRead?.(grants);
    const next = compute(grants, attempt > 0);
    if (attempt > 0 && sameEntries(next, grants.map(grantEntry))) return;
    try {
      await putGrantSet(agentId, token, next, etag);
      return;
    } catch (err) {
      if (attempt > 0 || !retryable(err)) throw err;
    }
  }
}

// revokeAgentGrant removes one grant: fresh read, drop the target, PUT the
// rest. A grant added since the caller last loaded the list survives.
export async function revokeAgentGrant(agentId: string, token: string, target: GrantKey): Promise<void> {
  await updateGrantSet(agentId, token, (current) => withoutGrant(current, target));
}
