// Skquad main-menu navigation logic (S-119, flattened in S-397).
// Pure, browser-independent helpers so the menu is unit-testable without
// React. S-397 removed the expandable Squads and Agents groups: both are
// plain items that open the Squads cards and the Agents directory.

export function agentHref(squadId: string, agentId: string): string {
  return `/squads/${squadId}/agents/${agentId}`;
}

// squadIdFromPath returns the squad id when the route is inside a specific
// squad (e.g. /squads/abc/board → "abc"), or "" for /squads itself and
// every non-squad route.
export function squadIdFromPath(pathname: string): string {
  const match = /^\/squads\/([^/]+)/.exec(pathname ?? "");
  return match ? match[1] : "";
}

// agentDetailActive is true on an agent's own page (/squads/<id>/agents/<agentId>/…).
export function agentDetailActive(pathname: string): boolean {
  return /^\/squads\/[^/]+\/agents\/[^/]+/.test(pathname ?? "");
}

// S-397: which flat menu item is highlighted. Agent pages belong to Agents
// (the directory is how you reach them); every other squad route, including
// a squad's own Agents tab, belongs to Squads.
export function navItemActive(pathname: string, href: string): boolean {
  const path = pathname ?? "";
  if (href === "/agents") return path === "/agents" || path.startsWith("/agents/") || agentDetailActive(path);
  if (href === "/squads") return (path === "/squads" || path.startsWith("/squads/")) && !agentDetailActive(path);
  return path === href || path.startsWith(`${href}/`);
}
