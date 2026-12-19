"use client";

import Image from "next/image";
import Link from "next/link";
import { usePathname, useSearchParams } from "next/navigation";
import { useLayoutEffect, useRef, useState, useSyncExternalStore, type ComponentType, type ReactNode } from "react";
import { isPlatformAdmin } from "../lib/aimodels";
import { initialExpanded, persistExpanded } from "../lib/collapsible";
import { useAuth } from "../lib/auth";
import { useAttention } from "../lib/useAttention";
import { useApi } from "../lib/useApi";
import type { Agent, Squad, Task } from "../lib/api";
import { ThemeToggle } from "./ThemeToggle";
import { NotificationBell } from "./NotificationBell";
import { UserMenu } from "./UserMenu";
import {
  IconAgents, IconAudit, IconCloud, IconContext, IconCosts, IconDashboard, IconFolder,
  IconHome, IconInbox, IconKey, IconMenu, IconMore, IconSettings, IconSidebar, IconSquads, IconUser,
} from "./icons";
import { agentIdFromPath, breadcrumbsForPath, taskIdFromPath } from "../lib/breadcrumbs";
import { formatTaskRef } from "../lib/taskRef";
import { buildInfo, versionLabel } from "../lib/buildInfo";
import { SquadTabs } from "./SquadTabs";
import { navItemActive, squadIdFromPath } from "../lib/menu";
import { orText } from "../lib/format";
import { resolveSettingsTab, settingsTabFromQuery } from "./SettingsTabs";
import "./AppShell.css";

type NavItem = { href: string; label: string; Icon: ComponentType<{ size?: number }> };

const workspace = [
  { href: "/dashboard", label: "Dashboard", Icon: IconDashboard },
  { href: "/squads", label: "Squads", Icon: IconSquads },
  { href: "/agents", label: "Agents", Icon: IconAgents },
  { href: "/inbox", label: "Inbox", Icon: IconInbox },
];

function managementNav(isAdmin: boolean) {
  return [
    isAdmin
      ? { href: "/settings?tab=ai-models", label: "AI Models", Icon: IconCloud }
      : { href: "/settings?tab=providers", label: "AI providers", Icon: IconCloud },
    { href: "/settings/resources", label: "Resources", Icon: IconFolder },
    ...(isAdmin ? [{ href: "/settings?tab=templates", label: "Templates", Icon: IconContext }] : []),
    { href: "/costs", label: "Cost management", Icon: IconCosts },
  ];
}

export function tailNavForRole(role: string | undefined | null) {
  const isAdmin = isPlatformAdmin(role);
  return [
    ...(isAdmin ? [{ href: "/settings?tab=users", label: "Users", Icon: IconUser }] : []),
    { href: "/settings?tab=permissions", label: "Permissions", Icon: IconKey },
    ...(isAdmin ? [{ href: "/audit", label: "Audit trail", Icon: IconAudit }] : []),
    { href: "/settings", label: "Settings", Icon: IconSettings },
  ];
}

// Theme controls and workspace links move to different landmarks on phones.
const phoneQuery = "(width < 768px)";
function subscribePhone(onChange: () => void) {
  const query = window.matchMedia?.(phoneQuery);
  query?.addEventListener("change", onChange);
  return () => query?.removeEventListener("change", onChange);
}

function isPhone() {
  return window.matchMedia?.(phoneQuery).matches ?? false;
}

function sidebarStorage() {
  try {
    return typeof window === "undefined" ? null : window.localStorage;
  } catch {
    // Browsers can block access to storage. The toggle still works on this page.
    return null;
  }
}

function TopBar({ crumbs, phone, menuOpen, onOpen, expanded, onToggle }: {
  readonly crumbs: ReturnType<typeof breadcrumbsForPath>;
  readonly phone: boolean;
  readonly menuOpen: boolean;
  readonly onOpen: () => void;
  readonly expanded: boolean;
  readonly onToggle: () => void;
}) {
  const toggleLabel = expanded ? "Collapse sidebar" : "Expand sidebar";
  return (
    <header className="topbar">
      {!phone && (
        <>
          <button
            type="button"
            className="icon-btn sidebar-toggle"
            aria-label={toggleLabel}
            title={toggleLabel}
            aria-controls="desktop-sidebar"
            aria-expanded={expanded}
            onClick={onToggle}
          >
            <IconSidebar size={19} expanded={expanded} />
          </button>
          <button className="shell-menu-trigger" type="button" onClick={onOpen}
            aria-expanded={menuOpen} aria-haspopup="dialog" aria-label="Open menu">
            <IconMenu size={20} />
          </button>
        </>
      )}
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
        <NotificationBell />
        {!phone && <ThemeToggle />}
      </div>
    </header>
  );
}

function NavLink({
  active,
  item,
  badge = 0,
  phone = false,
}: {
  readonly active: boolean;
  readonly item: NavItem;
  readonly badge?: number;
  readonly phone?: boolean;
}) {
  const home = phone && item.href === "/dashboard";
  const Icon = home ? IconHome : item.Icon;
  const label = home ? "Home" : item.label;
  const railClass = active ? "nav-item active" : "nav-item";
  return (
    <Link
      href={item.href}
      className={phone ? undefined : railClass}
      aria-current={active ? "page" : undefined}
      aria-label={badge > 0 ? `${label}, ${badge} unread` : undefined}
    >
      <span className="nav-item-main">
        <Icon size={phone ? 21 : 16} />
        <span className="nav-item-label">{label}</span>
      </span>
      {badge > 0 && <span className="nav-badge">{phone && badge > 99 ? "99+" : badge}</span>}
    </Link>
  );
}

function PhoneNav({ pathname, inboxBadge, menuOpen, onOpen }: {
  readonly pathname: string;
  readonly inboxBadge: number;
  readonly menuOpen: boolean;
  readonly onOpen: () => void;
}) {
  const current = workspace.find((item) => navItemActive(pathname, item.href));
  return (
    <nav className="phone-nav" aria-label="Primary navigation">
      {workspace.map((item) => (
        <NavLink key={item.href} item={item} active={current === item} phone badge={item.href === "/inbox" ? inboxBadge : 0} />
      ))}
      <button type="button" aria-expanded={menuOpen} aria-haspopup="dialog" onClick={onOpen}
        aria-current={current ? undefined : "location"}>
        <IconMore size={21} />
        More
      </button>
    </nav>
  );
}

function MenuDrawer({ children, onClose }: { readonly children: ReactNode; readonly onClose: () => void }) {
  const ref = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const dialog = ref.current;
    if (!dialog) return;
    dialog.showModal();
    // Close before DOM removal so the browser restores focus to the trigger.
    return () => dialog.close();
  }, []);
  return (
    <dialog
      ref={ref}
      aria-label="Navigation menu"
      className="shell-menu-drawer"
      onCancel={onClose}
      onClick={(event) => {
        if (event.target === event.currentTarget || (event.target as Element).closest("a")) onClose();
      }}
    >
      {children}
    </dialog>
  );
}

function PrimaryRail({
  pathname,
  user,
  logout,
  inboxBadge,
  phone,
  onClose,
}: {
  readonly pathname: string;
  readonly user: ReturnType<typeof useAuth>["user"];
  readonly logout: ReturnType<typeof useAuth>["logout"];
  readonly inboxBadge: number;
  readonly phone: boolean;
  readonly onClose?: () => void;
}) {
  const isAdmin = isPlatformAdmin(user?.role);
  const management = managementNav(isAdmin);
  const administration = tailNavForRole(user?.role);
  const query = useSearchParams();
  const activeTabHref = pathname === "/settings"
    ? `/settings?tab=${resolveSettingsTab(settingsTabFromQuery(query.toString()) ?? "providers", isAdmin)}`
    : null;
  const selected = [...workspace, ...management, ...administration].find((item) =>
    item.href === activeTabHref || navItemActive(pathname, item.href),
  );
  function link(item: NavItem) {
    return <NavLink key={item.href} active={selected === item} item={item} badge={item.href === "/inbox" ? inboxBadge : 0} />;
  }
  return (
    <nav id={onClose ? undefined : "desktop-sidebar"} className="rail shell-rail" aria-label={phone ? "More navigation" : "Primary navigation"}>
      <div className="rail-brand-block">
        <Link href="/dashboard" className="rail-brand" aria-label="Skquad dashboard">
          <Image src="/skquad-logo-64.png" width={42} height={42} alt="" className="rail-brand-logo" priority />
          <span className="rail-wordmark">skquad</span>
        </Link>
        {/* S-141: the UI's own release version, baked in at build time.
            S-416: on the wordmark's line, at its right end (Sidebar board). */}
        <span
          className="rail-brand-version"
          title={`Skquad UI ${buildInfo.version} \u00b7 commit ${buildInfo.shortCommit}`}
        >
          {versionLabel}
        </span>
        {onClose && <button type="button" className="shell-menu-close" aria-label="Close menu" onClick={onClose}>×</button>}
      </div>
      {!phone && (
        <>
          <div className="rail-label">Workspace</div>
          {workspace.map(link)}
        </>
      )}
      <div className="rail-label">Management</div>
      {management.map(link)}
      <div className="rail-label">{isAdmin ? "Administration" : "Preferences"}</div>
      {administration.map(link)}
      <div className="rail-footer">
        {phone && <div className="shell-theme">Theme <ThemeToggle /></div>}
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
  const [expanded, setExpanded] = useState(() => initialExpanded("sidebar", sidebarStorage(), true));
  const [lastPath, setLastPath] = useState(pathname);
  const phone = useSyncExternalStore(subscribePhone, isPhone, () => false);

  const squadContextId = squadIdFromPath(pathname);
  // Only squad routes need these hints. The shell survives navigation,
  // so don't show the previous task or agent while the new one loads.
  const isAdmin = isPlatformAdmin(user?.role);
  const squadPath = isAdmin ? "/squads?all=true" : "/squads";
  const squads = useApi<Squad[]>(squadContextId ? squadPath : "", 0, {
    resetOnPathChange: true,
    // Changes to a squad's name or mission can be saved on another tab.
    revalidateKey: squadContextId ? pathname : undefined,
  });
  // Agent-name hint for breadcrumbs on agent pages.
  const agentId = agentIdFromPath(pathname);
  const squadAgents = useApi<Agent[]>(
    squadContextId && agentId ? `/squads/${squadContextId}/agents` : "",
    0,
    { resetOnPathChange: true },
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
  const crumbTask = useApi<Task>(crumbTaskId ? `/tasks/${crumbTaskId}` : "", 0, { resetOnPathChange: true });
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

  const openMenu = () => setMenuOpen(true);
  const closeMenu = () => setMenuOpen(false);
  function toggleSidebar() {
    setExpanded(!expanded);
    persistExpanded(sidebarStorage(), "sidebar", !expanded);
  }
  const navigation = { pathname, user, logout, inboxBadge, phone };
  return (
    <div className={`shell${menuOpen ? " drawer-open" : ""}${expanded ? "" : " rail-collapsed"}`}>
      {phone ? (
        <PhoneNav pathname={pathname} inboxBadge={inboxBadge} menuOpen={menuOpen} onOpen={openMenu} />
      ) : <PrimaryRail {...navigation} />}
      {menuOpen && (
        <MenuDrawer onClose={closeMenu}>
          <PrimaryRail {...navigation} onClose={closeMenu} />
        </MenuDrawer>
      )}
      <div className="content-col">
        <TopBar crumbs={breadcrumbs} phone={phone} menuOpen={menuOpen} onOpen={openMenu}
          expanded={expanded} onToggle={toggleSidebar} />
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
