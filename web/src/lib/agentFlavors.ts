// S-294 — agent flavors logic layer.
//
// A flavor is a named toolchain profile ("base", "node-dev", ...) the
// user picks at agent creation or in the Configuration tab. The
// control-plane GET /agent-flavors endpoint advertises the selectable
// set (the chart's agentFlavors map IS the allowlist; "base" is always
// present and maps to the platform default agent image). The UI only
// ever submits the flavor NAME — image resolution is server-side.

import type { Agent } from "./api";

export type AgentFlavor = {
  name: string;
  image?: string;
  default?: boolean;
};

export const DEFAULT_AGENT_FLAVOR = "base";

export type AgentFlavorsPayload = { flavors?: AgentFlavor[] } | null | undefined;

// fallbackAgentFlavors is what the pickers render when the endpoint has
// not answered (yet) or the deployment predates S-294: base only, which
// is always a valid choice.
export const FALLBACK_AGENT_FLAVORS: AgentFlavor[] = [
  { name: DEFAULT_AGENT_FLAVOR, default: true },
];

// parseAgentFlavors normalises the endpoint payload: drops malformed
// entries, guarantees a base option, and falls back to base-only for an
// empty/failed response so the dropdown is never empty.
export function parseAgentFlavors(payload: AgentFlavorsPayload): AgentFlavor[] {
  const raw = Array.isArray(payload?.flavors) ? payload.flavors : [];
  const seen = new Set<string>();
  const flavors: AgentFlavor[] = [];
  for (const entry of raw) {
    const name = typeof entry?.name === "string" ? entry.name.trim().toLowerCase() : "";
    if (!name || seen.has(name)) continue;
    seen.add(name);
    flavors.push({ name, image: entry.image ?? undefined, default: Boolean(entry.default) });
  }
  if (!seen.has(DEFAULT_AGENT_FLAVOR)) {
    flavors.unshift({ name: DEFAULT_AGENT_FLAVOR, default: true });
  }
  return flavors;
}

// flavorLabel renders a flavor name human-friendly ("node-dev" →
// "Node dev"); base gets an explicit default marker.
export function flavorLabel(flavor: AgentFlavor): string {
  const base = flavor.name
    .split("-")
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join(" ");
  return flavor.name === DEFAULT_AGENT_FLAVOR ? `${base} (default)` : base;
}

// agentFlavorOf resolves an agent's effective flavor: agents predating
// S-294 (or payloads without the field) are "base".
export function agentFlavorOf(agent: Pick<Agent, "flavor"> | null | undefined): string {
  const flavor = agent?.flavor?.trim().toLowerCase();
  return flavor === undefined || flavor === "" ? DEFAULT_AGENT_FLAVOR : flavor;
}

// flavorRebuildNote is the save-time UX hint: switching flavor
// re-resolves the agent's container image and the operator rolls the
// pod. Returns "" when the flavor did not change.
export function flavorRebuildNote(previous: string, next: string): string {
  return agentFlavorOf({ flavor: previous }) === agentFlavorOf({ flavor: next })
    ? ""
    : `Flavor changed to ${agentFlavorOf({ flavor: next })} — the agent pod is being rebuilt with the new toolchain image.`;
}
