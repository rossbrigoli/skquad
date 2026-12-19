// S-140: inline SVG icons for the primary rail menu. Stroke-based 16px
// glyphs that inherit `currentColor`, so they follow the nav item's theme
// state (muted → bright) without extra CSS. No icon dependency added —
// The web app deliberately stays on a tiny dependency footprint.

type IconProps = { readonly size?: number };

function base(size = 16) {
  return {
    width: size,
    height: size,
    viewBox: "0 0 24 24",
    fill: "none",
    stroke: "currentColor",
    strokeWidth: 2,
    strokeLinecap: "round" as const,
    strokeLinejoin: "round" as const,
    "aria-hidden": true as const,
    focusable: "false" as const,
  };
}

export function IconDashboard({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <rect x="3" y="3" width="7" height="9" rx="1" />
      <rect x="14" y="3" width="7" height="5" rx="1" />
      <rect x="14" y="12" width="7" height="9" rx="1" />
      <rect x="3" y="16" width="7" height="5" rx="1" />
    </svg>
  );
}

export function IconInbox({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <polyline points="22 12 16 12 14 15 10 15 8 12 2 12" />
      <path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z" />
    </svg>
  );
}

// S-207/S-234: Gmail/Outlook-style read-state markers for inbox rows.
// Unread = closed, filled envelope (the flap crease is punched out of
// the fill with an even-odd rule so it reads on any theme). Read =
// the OPEN envelope (flap raised), plain outline on the same 24px
// stroke grid as the rest of the icon set.
export function IconEnvelopeUnread({ size }: IconProps) {
  return (
    <svg {...base(size)} fill="currentColor" stroke="none">
      <path
        fillRule="evenodd"
        clipRule="evenodd"
        d="M2 6a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V6zm2 -.4 8 6.2 8-6.2v1.8l-8 6.2-8-6.2z"
      />
    </svg>
  );
}

export function IconEnvelopeRead({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <path d="M21.2 8.4c.5.38.8.97.8 1.6v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V10a2 2 0 0 1 .8-1.6l8-6a2 2 0 0 1 2.4 0l8 6Z" />
      <path d="m22 10-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 10" />
    </svg>
  );
}

export function IconSquads({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <path d="M17 21v-2a4 4 0 0 0-4-4H5a4 4 0 0 0-4 4v2" />
      <circle cx="9" cy="7" r="4" />
      <path d="M23 21v-2a4 4 0 0 0-3-3.87" />
      <path d="M16 3.13a4 4 0 0 1 0 7.75" />
    </svg>
  );
}

export function IconAgents({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <rect x="4" y="7" width="16" height="12" rx="2" />
      <path d="M12 7V4" />
      <circle cx="12" cy="2.5" r="1.2" />
      <circle cx="9" cy="12.5" r="1" fill="currentColor" stroke="none" />
      <circle cx="15" cy="12.5" r="1" fill="currentColor" stroke="none" />
      <path d="M9 16h6" />
      <path d="M1.5 11v4" />
      <path d="M22.5 11v4" />
    </svg>
  );
}

// S-172: icons for squad-section tabs and nav sub-items. Same stroke
// style as the rail icons; sized down by callers.
// S-211: robot glyph for the squad Overview agent tiles.
export function IconRobot({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <rect x="5" y="8" width="14" height="11" rx="2" />
      <line x1="12" y1="4" x2="12" y2="8" />
      <circle cx="12" cy="3.5" r="1" />
      <circle cx="9.5" cy="13" r="1.2" fill="currentColor" stroke="none" />
      <circle cx="14.5" cy="13" r="1.2" fill="currentColor" stroke="none" />
      <line x1="9" y1="16.5" x2="15" y2="16.5" />
      <line x1="2.5" y1="11.5" x2="5" y2="11.5" />
      <line x1="19" y1="11.5" x2="21.5" y2="11.5" />
    </svg>
  );
}

export function IconOverview({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <circle cx="12" cy="12" r="9" />
      <circle cx="12" cy="12" r="2.5" fill="currentColor" stroke="none" />
      <path d="M12 3v3.5" />
      <path d="M12 17.5V21" />
      <path d="M3 12h3.5" />
      <path d="M17.5 12H21" />
    </svg>
  );
}

export function IconBoard({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <rect x="3" y="3" width="5.5" height="18" rx="1" />
      <rect x="9.75" y="3" width="5.5" height="13" rx="1" />
      <rect x="16.5" y="3" width="4.5" height="8" rx="1" />
    </svg>
  );
}

export function IconContext({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
      <polyline points="14 2 14 8 20 8" />
      <path d="M8 13h8" />
      <path d="M8 17h5" />
    </svg>
  );
}

export function IconCosts({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <line x1="12" y1="2" x2="12" y2="22" />
      <path d="M17 5H9.5a3.5 3.5 0 0 0 0 7h5a3.5 3.5 0 0 1 0 7H6" />
    </svg>
  );
}

export function IconSettings({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 1 1-2.83 2.83l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 1 1-4 0v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 1 1-2.83-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 1 1 0-4h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 1 1 2.83-2.83l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 1 1 4 0v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 1 1 2.83 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 1 1 0 4h-.09a1.65 1.65 0 0 0-1.51 1z" />
    </svg>
  );
}

export function IconAbout({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <circle cx="12" cy="12" r="10" />
      <line x1="12" y1="16" x2="12" y2="12" />
      <line x1="12" y1="8" x2="12.01" y2="8" />
    </svg>
  );
}

export function IconAudit({ size }: IconProps) {
  // TG-9: shield-with-check — audit & metering surface.
  return (
    <svg {...base(size)}>
      <path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10z" />
      <polyline points="9 12 11 14 15 10" />
    </svg>
  );
}

export function IconCloud({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <path d="M17.5 19a4.5 4.5 0 1 0-.42-8.98 6 6 0 1 0-11.06 3.05A3.5 3.5 0 0 0 7 19.5h10.5z" />
    </svg>
  );
}

// S-397: squad card glyph: three agents (one lead, two members), the
// "team of non-human members" mark on the Squads cards.
export function IconSquadTeam({ size = 26 }: IconProps) {
  return (
    <svg {...base(size)} viewBox="0 0 26 26" strokeWidth={1.6}>
      <rect x="8" y="3" width="10" height="8" rx="2" />
      <path d="M11 7h.01M15 7h.01M13 11v2" />
      <rect x="2" y="14" width="9" height="7" rx="2" />
      <path d="M5 17.5h.01M8 17.5h.01" />
      <rect x="15" y="14" width="9" height="7" rx="2" />
      <path d="M18 17.5h.01M21 17.5h.01M6.5 14l3-1M19.5 14l-3-1" />
    </svg>
  );
}

// S-416: the dashboard date-range button (calendar) and its disclosure
// chevron, drawn as on the Dashboard board.
export function IconCalendar({ size = 14 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <rect x="3" y="5" width="18" height="16" rx="2" />
      <path d="M3 10h18M8 3v4M16 3v4" />
    </svg>
  );
}

// S-442: routines (the repeat arrows) and "New routine".
export function IconRepeat({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="m17 2 4 4-4 4" />
      <path d="M3 11v-1a4 4 0 0 1 4-4h14" />
      <path d="m7 22-4-4 4-4" />
      <path d="M21 13v1a4 4 0 0 1-4 4H3" />
    </svg>
  );
}

export function IconPlus({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)}>
      <path d="M12 5v14M5 12h14" />
    </svg>
  );
}

export function IconChevronDown({ size = 12 }: IconProps) {
  return (
    <svg {...base(size)}>
      <path d="m6 9 6 6 6-6" />
    </svg>
  );
}

// S-426: the directory search fields (Agents, Squads).
export function IconSearch({ size = 14 }: IconProps) {
  return (
    <svg {...base(size)}>
      <circle cx="11" cy="11" r="7" />
      <path d="m20 20-3.5-3.5" />
    </svg>
  );
}

// S-443: Workspace explorer — file kinds and the file actions.
export function IconFolder({ size = 18 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V18a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" />
    </svg>
  );
}

export function IconFile({ size = 18 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z" />
      <path d="M14 3v5h5M9 13h6M9 17h4" />
    </svg>
  );
}

export function IconFolderPlus({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M3 7a2 2 0 0 1 2-2h4l2 2.5h8a2 2 0 0 1 2 2V18a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" />
      <path d="M12 11v6M9 14h6" />
    </svg>
  );
}

export function IconFilePlus({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M14 3H7a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V8z" />
      <path d="M14 3v5h5M12 11v6M9 14h6" />
    </svg>
  );
}

export function IconUpload({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M12 15V4M7 9l5-5 5 5M4 15v3a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-3" />
    </svg>
  );
}

export function IconDownload({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M12 4v11M7 10l5 5 5-5M4 15v3a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-3" />
    </svg>
  );
}

export function IconPencil({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M4 20h4L19 9a2.8 2.8 0 0 0-4-4L4 16z" />
      <path d="m13.5 6.5 4 4" />
    </svg>
  );
}

export function IconCopy({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <rect x="8" y="8" width="12" height="12" rx="2" />
      <path d="M16 8V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v8a2 2 0 0 0 2 2h2" />
    </svg>
  );
}

export function IconClipboard({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <rect x="8" y="3" width="8" height="4" rx="1" />
      <path d="M16 5h2a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2h2" />
    </svg>
  );
}

export function IconTrash({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M4 7h16M10 11v6M14 11v6M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12M9 7V4h6v3" />
    </svg>
  );
}

export function IconRefresh({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M20 11a8 8 0 0 0-14.6-4.5L4 8M4 4v4h4M4 13a8 8 0 0 0 14.6 4.5L20 16M20 20v-4h-4" />
    </svg>
  );
}

export function IconHome({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M4 11 12 4l8 7M6 9.5V20h12V9.5M10 20v-5h4v5" />
    </svg>
  );
}

export function IconMenu({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <path d="M4 6h16M4 12h16M4 18h16" />
    </svg>
  );
}

export function IconSidebar({ size, expanded }: IconProps & { readonly expanded: boolean }) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <rect x="2.5" y="4" width="19" height="16" rx="2.5" />
      <path d="M9 4v16" />
      <path d={expanded ? "m16.5 9-3 3 3 3" : "m14 9 3 3-3 3"} />
    </svg>
  );
}

export function IconMore({ size }: IconProps) {
  return (
    <svg {...base(size)} fill="currentColor" stroke="none">
      <circle cx="5" cy="12" r="1.8" />
      <circle cx="12" cy="12" r="1.8" />
      <circle cx="19" cy="12" r="1.8" />
    </svg>
  );
}

export function IconUser({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <circle cx="12" cy="8" r="4" />
      <path d="M4 21v-1a5 5 0 0 1 5-5h6a5 5 0 0 1 5 5v1" />
    </svg>
  );
}

export function IconKey({ size }: IconProps) {
  return (
    <svg {...base(size)}>
      <circle cx="8" cy="15" r="5" />
      <path d="m11.5 11.5 9-9M16 7l3 3M19 4l2 2" />
    </svg>
  );
}

export function IconArrowUp({ size = 16 }: IconProps) {
  return (
    <svg {...base(size)} strokeWidth={1.75}>
      <path d="M12 19V5M6 11l6-6 6 6" />
    </svg>
  );
}
