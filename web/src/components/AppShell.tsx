"use client";

import Image from "next/image";
import Link from "next/link";
import { usePathname } from "next/navigation";
import { useState, type ComponentType, type ReactNode } from "react";
import { useAuth } from "../lib/auth";
import { useAttention } from "../lib/useAttention";
import { useApi } from "../lib/useApi";
import type { Agent, Squad, Task } from "../lib/api";
import { ThemeToggle } from "./ThemeToggle";
import { NotificationBell } from "./NotificationBell";
import { UserMenu } from "./UserMenu";
import { IconAgents, IconAudit, IconCosts, IconDashboard, IconInbox, IconSettings, IconSquads } from "./icons";
import { agentIdFromPath, breadcrumbsForPath, taskIdFromPath } from "../lib/breadcrumbs";
import { formatTaskRef } from "../lib/taskRef";
import { buildInfo, versionLabel } from "../lib/buildInfo";
import { SquadTabs } from "./SquadTabs";
import { navItemActive, squadIdFromPath } from "../lib/menu";
import { orText } from "../lib/format";

// S-397 (UI v3): a flat menu. Squads and Agents no longer expand into
// child items; they open the Squads cards and the Agents directory.
// S-140: every top-level menu item carries a 16px icon so the rail reads
// less bare. Icons live in components/icons.tsx and inherit currentColor.
const headNav = [
  { href: "/dashboard", label: "Dashboard", Icon: IconDashboard },
  { href: "/inbox", label: "Inbox", Icon: IconInbox },
  { href: "/squads", label: "Squads", Icon: IconSquads },
  { href: "/agents", label: "Agents", Icon: IconAgents },
];
const tailNav = [
  // S-224: "Costs" → "Cost Management" (tabbed cost + budget surface).
  // S-416: sentence case, as the Sidebar board has it. About moved into
  // the user menu (the board's rail ends at Settings).
  { href: "/costs", label: "Cost management", Icon: IconCosts },
  { href: "/settings", label: "Settings", Icon: IconSettings },
];

// TG-9 slice C: platform admins get the Audit & Metering drill-down in
// the rail (mirrors the backend: GET /audit is admin-only). Squad owners
// reach the same page squad-scoped via direct link / squad pages.
const AUDIT_NAV_ITEM = { href: "/audit", label: "Audit & metering", Icon: IconAudit };

export function tailNavForRole(role: string | undefined | null) {
  return role === "platform_admin"
    ? [tailNav[0], AUDIT_NAV_ITEM, ...tailNav.slice(1)]
    : tailNav;
}

// S-127: slim top nav bar spanning the content area. Breadcrumbs on the
// left (derived from the route), theme selector pinned to the right end,
// replacing the old floating ThemeToggle that overlapped page actions.
function TopBar({ crumbs }: { readonly crumbs: ReturnType<typeof breadcrumbsForPath> }) {
  return (
    <header className="topbar">
      <nav className="topbar-crumbs" aria-label="Breadcrumb">
        {crumbs.map((crumb, index) => (
          <span key={`${crumb.href ?? crumb.label}-${index}`} className="crumb">
            {index > 0 ? <span className="crumb-sep" aria-hidden="true">/</span> : null}
            {crumb.href ? (
              <Link href={crumb.href} className="crumb-link">
                {crumb.label}
              </Link>
            ) : (
              <span className="crumb-current" aria-current="page">
                {crumb.label}
              </span>
            )}
          </span>
        ))}
      </nav>
      <div className="topbar-actions">
        {/* S-193: bell sits immediately left of the theme switcher. */}
        <NotificationBell />
        <ThemeToggle />
      </div>
    </header>
  );
}

function NavLink({
  pathname,
  item,
  badge = 0,
}: {
  readonly pathname: string;
  readonly item: { href: string; label: string; Icon: ComponentType<{ size?: number }> };
  readonly badge?: number;
}) {
  return (
    <Link href={item.href} className={navItemActive(pathname, item.href) ? "nav-item active" : "nav-item"}>
      <span className="nav-item-main">
        <item.Icon />
        {item.label}
      </span>
      {badge > 0 ? <span className="nav-badge">{badge}</span> : null}
    </Link>
  );
}

function PrimaryRail({
  pathname,
  user,
  logout,
  inboxBadge,
}: {
  readonly pathname: string;
  readonly user: ReturnType<typeof useAuth>["user"];
  readonly logout: ReturnType<typeof useAuth>["logout"];
  readonly inboxBadge: number;
}) {
  return (
    <nav className="rail rail-primary" aria-label="Primary navigation">
      <div className="rail-brand-block">
        <Link href="/dashboard" className="rail-brand" aria-label="Skquad dashboard">
          <Image src="/skquad-logo-64.png" width={42} height={42} alt="" className="rail-brand-logo" priority />
          skquad
        </Link>
        {/* S-141: the UI's own release version, baked in at build time.
            S-416: on the wordmark's line, at its right end (Sidebar board). */}
        <span
          className="rail-brand-version"
          title={`Skquad UI ${buildInfo.version} \u00b7 commit ${buildInfo.shortCommit}`}
        >
          {versionLabel}
        </span>
      </div>
      {headNav.map((item) => (
        <NavLink key={item.href} pathname={pathname} item={item} badge={item.href === "/inbox" ? inboxBadge : 0} />
      ))}
      {tailNavForRole(user?.role).map((item) => (
        <NavLink key={item.href} pathname={pathname} item={item} />
      ))}
      <div className="rail-footer">
        <UserMenu user={user} onSignOut={logout} />
      </div>
    </nav>
  );
}

// S-167: single-rail shell. The contextual secondary column is gone —
// squad section navigation is a horizontal SquadTabs bar rendered at
// the top of the content area (every squad route except the agent
// detail screen, which owns its own tabs).
function findNameById(
  list: { id: string; name?: string }[] | null | undefined,
  id: string | null | undefined,
): string | undefined {
  if (!id) {
    return undefined;
  }
  return (list ?? []).find((x) => x.id === id)?.name;
}

export function AppShell({ children }: { readonly children: ReactNode }) {
  const pathname = usePathname();
  const { user, logout } = useAuth();
  // S-201: the Inbox badge is the unread inbox count, not the whole
  // attention queue.
  const { inboxUnread } = useAttention();
  const inboxBadge = inboxUnread;
  const [menuOpen, setMenuOpen] = useState(false);
  const [lastPath, setLastPath] = useState(pathname);

  const squadContextId = squadIdFromPath(pathname);
  // Squad names for the breadcrumbs. S-166: platform admins see all squads.
  const isAdmin = user?.role === "platform_admin";
  const squads = useApi<Squad[]>(isAdmin ? "/squads?all=true" : "/squads");
  // Agent-name hint for breadcrumbs on agent pages.
  const agentId = agentIdFromPath(pathname);
  const squadAgents = useApi<Agent[]>(
    squadContextId && agentId ? `/squads/${squadContextId}/agents` : "",
  );
  // S-127 breadcrumb hints: resolve dynamic [id]/[agentId] segments to
  // human names from data AppShell already loads; task pages fall back to
  // a generic "Task" label (task data lives deeper in the page).
  const squadHint = findNameById(squads.data, squadContextId);
  const squadMission = orText((squads.data ?? []).find((x) => x.id === squadContextId)?.mission, undefined);
  const agentHint = findNameById(squadAgents.data, agentId);
  // S-184: on task detail routes, load the task so the crumb can show the
  // short "T-<n>" ref instead of the old 404-ing "Tasks" segment.
  const crumbTaskId = taskIdFromPath(pathname);
  const crumbTask = useApi<Task>(crumbTaskId ? `/tasks/${crumbTaskId}` : "");
  const taskHint = formatTaskRef(crumbTask.data);
  const breadcrumbs = breadcrumbsForPath(pathname, {
    squadName: squadHint,
    agentName: agentHint,
    taskName: taskHint || undefined,
  });

  // Navigating closes the drawer so you never land on a covered page.
  // Render-time adjustment (React's recommended pattern) avoids a cascading
  // setState inside an effect.
  if (lastPath !== pathname) {
    setLastPath(pathname);
    if (menuOpen) setMenuOpen(false);
  }

  return (
    <div className={`shell${menuOpen ? " drawer-open" : ""}`}>
      <button
        type="button"
        className="menu-button"
        aria-label={menuOpen ? "Close menu" : "Open menu"}
        aria-expanded={menuOpen}
        onClick={() => setMenuOpen((open) => !open)}
      >
        {menuOpen ? "✕" : "☰"}
      </button>
      <div className="drawer-backdrop" aria-hidden="true" onClick={() => setMenuOpen(false)} />
      <PrimaryRail pathname={pathname} user={user} logout={logout} inboxBadge={inboxBadge} />
      <div className="content-col">
        <TopBar crumbs={breadcrumbs} />
        <main className="content">
          {/* S-167: squad section tabs replace the secondary rail. Hidden
              on the agent detail screen, which owns its own tabs (S-169).
              S-416: inside the content column, under the squad header. */}
          {squadContextId && !agentId ? (
            <SquadTabs squadId={squadContextId} name={squadHint} subtitle={squadMission} />
          ) : null}
          {children}
        </main>
      </div>
    </div>
  );
}
