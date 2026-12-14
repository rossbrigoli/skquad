// S-426: the Squads page filter (search, owner, status), the counterpart
// of the Agents directory filter in lib/directory.ts.
//
// A squad's status comes from its agents: "error" when any agent is in
// error, "active" when any is running, else "idle" (a squad without
// agents is idle).

import type { Squad } from "./api";
import type { DashboardSquad } from "./dashboard";
import { agentBucket } from "./directory";
import { orText } from "./format";

export type SquadStatus = "active" | "idle" | "error";
export type SquadStatusFilter = "all" | SquadStatus;

export function squadStatus(dash: DashboardSquad | undefined): SquadStatus {
  let running = false;
  for (const agent of dash?.agents ?? []) {
    const bucket = agentBucket(agent);
    if (bucket === "error") return "error";
    if (bucket === "running") running = true;
  }
  return running ? "active" : "idle";
}

// ownerNameFor: "you" for the signed-in user's own squads, else the name
// the dashboard resolved for the owner.
export function ownerNameFor(squad: Squad, dash: DashboardSquad | undefined, meId: string | undefined): string {
  if (meId && squad.owner_id === meId) return "you";
  return orText(dash?.owner_name, "another user");
}

export type SquadDirectoryFilter = {
  readonly query: string;
  readonly status: SquadStatusFilter;
  /** An owner id, or "" for every owner. */
  readonly ownerId: string;
};

export type SquadOwnerOption = { readonly id: string; readonly name: string };

export type SquadDirectory = {
  // Squads matching the search and owner, per status ("all" is the sum),
  // so the status control can show its counts before it is applied.
  readonly counts: Record<SquadStatusFilter, number>;
  readonly squads: Squad[];
  // Every owner among the squads, the signed-in user first ("You"), then
  // by name.
  readonly owners: SquadOwnerOption[];
};

function matchesSquad(squad: Squad, owner: string, query: string): boolean {
  if (!query) return true;
  return [squad.name, squad.mission, owner].some((field) => (field ?? "").toLowerCase().includes(query));
}

export function buildSquadDirectory(
  squads: readonly Squad[],
  dashSquads: ReadonlyMap<string, DashboardSquad>,
  meId: string | undefined,
  filter: SquadDirectoryFilter,
): SquadDirectory {
  const query = filter.query.trim().toLowerCase();
  const counts: Record<SquadStatusFilter, number> = { all: 0, active: 0, idle: 0, error: 0 };
  const shown: Squad[] = [];
  const owners = new Map<string, string>();
  const sorted = [...squads].sort((a, b) => a.name.localeCompare(b.name));
  for (const squad of sorted) {
    const dash = dashSquads.get(squad.id);
    const owner = ownerNameFor(squad, dash, meId);
    const ownerId = squad.owner_id ?? "";
    if (ownerId) owners.set(ownerId, owner === "you" ? "You" : owner);
    if (filter.ownerId && ownerId !== filter.ownerId) continue;
    if (!matchesSquad(squad, owner, query)) continue;
    const status = squadStatus(dash);
    counts.all += 1;
    counts[status] += 1;
    if (filter.status === "all" || filter.status === status) shown.push(squad);
  }
  const ownerList = [...owners].map(([id, name]) => ({ id, name }));
  ownerList.sort((a, b) => {
    if (a.id === meId) return -1;
    if (b.id === meId) return 1;
    return a.name.localeCompare(b.name);
  });
  return { counts, squads: shown, owners: ownerList };
}
