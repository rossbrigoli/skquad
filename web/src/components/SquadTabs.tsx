"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { IconBoard, IconCosts, IconOverview, IconSettings } from "./icons";

// S-167: squad section navigation. Was a contextual second sidebar
// column (SquadRail); now a horizontal tab bar rendered at the top of
// every squad screen (Overview / Board / Cost / Settings).
// S-172: each tab carries an icon like the parent menu items.
// S-211: the Agents tab is removed — the agent tiles and the
// "+ New agent" affordance now live on the Overview tab. The
// /squads/<id>/agents route still exists (deep links, agent detail).
// T-12: the Squad Context tab is removed — its content now lives
// inside the Settings tab. /squads/<id>/prompt redirects there.
export function SquadTabs({ squadId }: { readonly squadId: string }) {
  const pathname = usePathname();
  const tabs = [
    { href: `/squads/${squadId}`, label: "Overview", exact: true, Icon: IconOverview },
    { href: `/squads/${squadId}/board`, label: "Board", exact: false, Icon: IconBoard },
    { href: `/squads/${squadId}/cost`, label: "Cost", exact: false, Icon: IconCosts },
    // S-291 (ADR-0016 D8): Squad Configuration — Board Policy lives here.
    { href: `/squads/${squadId}/settings`, label: "Settings", exact: false, Icon: IconSettings },
  ];
  return (
    <nav className="squad-tabs" aria-label="Squad sections">
      {tabs.map((tab) => {
        const active = tab.exact ? pathname === tab.href : pathname.startsWith(tab.href);
        return (
          <Link
            key={tab.href}
            href={tab.href}
            className={active ? "squad-tab active" : "squad-tab"}
            aria-current={active ? "page" : undefined}
          >
            <span className="squad-tab-inner">
              <tab.Icon size={14} />
              {tab.label}
            </span>
          </Link>
        );
      })}
    </nav>
  );
}
