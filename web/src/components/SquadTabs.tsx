"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { IconSquads } from "./icons";

// S-167: squad section navigation. Was a contextual second sidebar
// column (SquadRail); now a horizontal tab bar rendered at the top of
// every squad screen (Overview / Board / Cost / Settings).
// S-211: the Agents tab is removed — the agent tiles and the
// "+ New agent" affordance now live on the Overview tab. The
// /squads/<id>/agents route still exists (deep links, agent detail).
// T-12: the Squad Context tab is removed — its content now lives
// inside the Settings tab. /squads/<id>/prompt redirects there.
// S-416 (UI v3 design): the squad screens open with the same header as
// the agent page (mark, name, one line under it) and the same underline
// tabs, text only. The header carries the page's h1.
export function SquadTabs({
  squadId,
  name,
  subtitle,
}: {
  readonly squadId: string;
  readonly name?: string;
  readonly subtitle?: string;
}) {
  const pathname = usePathname();
  const tabs = [
    { href: `/squads/${squadId}`, label: "Overview", exact: true },
    { href: `/squads/${squadId}/board`, label: "Board", exact: false },
    { href: `/squads/${squadId}/cost`, label: "Cost", exact: false },
    // S-291 (ADR-0016 D8): Squad Configuration — Board Policy lives here.
    { href: `/squads/${squadId}/settings`, label: "Settings", exact: false },
  ];
  return (
    <div className="squad-header">
      <div className="agent-header">
        <span className="agent-header-avatar" aria-hidden="true">
          <IconSquads size={18} />
        </span>
        <div className="agent-header-id">
          <div className="agent-header-title">
            <h1>{name ?? "Squad"}</h1>
          </div>
          {subtitle ? <div className="agent-header-sub squad-header-sub">{subtitle}</div> : null}
        </div>
      </div>
      <nav className="squad-tabs agent-tabs" aria-label="Squad sections">
        {tabs.map((tab) => {
          const active = tab.exact ? pathname === tab.href : pathname.startsWith(tab.href);
          return (
            <Link
              key={tab.href}
              href={tab.href}
              className={active ? "squad-tab active" : "squad-tab"}
              aria-current={active ? "page" : undefined}
            >
              {tab.label}
            </Link>
          );
        })}
      </nav>
    </div>
  );
}
