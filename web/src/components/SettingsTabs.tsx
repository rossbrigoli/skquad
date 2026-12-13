"use client";

// S-416: the Settings tab bar, shared by /settings and /settings/resources
// (SettingsResources board: the Resources page keeps the "Settings" title
// and this bar, with Resources selected). Resources is its own route; the
// other tabs live on /settings, so from the Resources page a tab opens
// /settings?tab=<id>, which the Settings page reads on load.

import { useRouter } from "next/navigation";

// S-117: "appearance" and "session" tabs removed — theme switching lives
// in the top-right ThemeToggle and session details/sign-out in the
// bottom-left UserMenu popover, both available on every page.
export type SettingsTab =
  | "providers"
  | "ai-models"
  | "access"
  | "prompt"
  | "templates"
  | "dead-letters"
  | "platform"
  | "notifications"
  | "grant-requests"
  | "standing-grants";

const SETTINGS_TAB_IDS: readonly SettingsTab[] = [
  "providers",
  "ai-models",
  "access",
  "prompt",
  "templates",
  "dead-letters",
  "platform",
  "notifications",
  "grant-requests",
  "standing-grants",
];

// settingsTabFromQuery reads ?tab= (null when absent or unknown).
export function settingsTabFromQuery(search: string): SettingsTab | null {
  const raw = new URLSearchParams(search).get("tab");
  return raw && (SETTINGS_TAB_IDS as readonly string[]).includes(raw) ? (raw as SettingsTab) : null;
}

// TabButton: one settings tab button (S-126 / S3358: keeps the ternary
// class logic out of the JSX tree).
function TabButton({ active, label, onClick }: { readonly active: boolean; readonly label: string; readonly onClick: () => void }) {
  return (
    <button type="button" className={active ? "active" : ""} aria-current={active ? "page" : undefined} onClick={onClick}>
      {label}
    </button>
  );
}

export function SettingsTabs({
  activeTab,
  isAdmin,
  onSelect,
}: {
  readonly activeTab: SettingsTab | "resources";
  readonly isAdmin: boolean;
  /** In-page switch on /settings; elsewhere a tab opens /settings?tab=<id>. */
  readonly onSelect?: (tab: SettingsTab) => void;
}) {
  const router = useRouter();
  const select = (tab: SettingsTab) => {
    if (onSelect) onSelect(tab);
    else router.push(`/settings?tab=${tab}`);
  };
  const tab = (id: SettingsTab, label: string) => (
    <TabButton active={activeTab === id} label={label} onClick={() => select(id)} />
  );
  return (
    <div className="tabs">
      {isAdmin ? tab("ai-models", "AI Models") : tab("providers", "AI providers")}
      <TabButton
        active={activeTab === "resources"}
        label="Resources"
        onClick={() => {
          if (activeTab !== "resources") router.push("/settings/resources");
        }}
      />
      {isAdmin ? tab("access", "Access") : null}
      {isAdmin ? tab("prompt", "Prompt") : null}
      {isAdmin ? tab("templates", "Prompt Templates") : null}
      {isAdmin ? tab("dead-letters", "Dead letters") : null}
      {isAdmin ? tab("platform", "Platform") : null}
      {/* TG-8 slice D: approval-workflow surfaces. Owners decide on their own
          resources and standing grants, so every signed-in human sees these
          tabs (the server scopes each list to the caller). */}
      {tab("grant-requests", "Grant Requests")}
      {tab("standing-grants", "Standing Grants")}
      {/* S-199: notification mute preferences are per-user, so every
          signed-in human sees this tab (not admin-only). */}
      {tab("notifications", "Notifications")}
    </div>
  );
}
