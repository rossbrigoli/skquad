import type { AgentBrowser } from "./api";

// S-375 (docs/browser-per-agent.md §6): how an agent's browser pod is
// shown. Ad-hoc chip classes, like the other non-agent state chips, so the
// agent StatusKey vocabulary stays untouched.
export type BrowserChip = {
  label: string;
  chipClass: string;
  detail: string;
};

const REASONS: Record<string, string> = {
  quota: "browser pod limit reached",
  image: "browser image cannot be pulled",
  crashloop: "browser keeps crashing",
  config: "browser not configured on the platform",
};

// "unknown" on a starting browser means the CP has no fresh status yet.
// On an error it is a failure the operator could not classify, so the
// error default applies; so does any reason outside the list.
function reasonText(state: "starting" | "error", reason: string | undefined, fallback: string): string {
  if (reason && Object.hasOwn(REASONS, reason)) return REASONS[reason];
  if (state === "starting" && reason === "unknown") return "status not confirmed yet";
  return fallback;
}

// browserChip returns null when nothing should render: the field is
// absent (per-agent mode off, older control plane) or the agent has no
// browser grant.
export function browserChip(browser: AgentBrowser | null | undefined): BrowserChip | null {
  if (!browser) return null;
  switch (browser.state) {
    case "online":
      return { label: "Online", chipClass: "chip-done", detail: "dedicated browser pod ready" };
    case "starting":
      return { label: "Starting", chipClass: "chip-pending", detail: reasonText("starting", browser.reason, "browser pod starting") };
    case "asleep":
      return { label: "Asleep", chipClass: "chip-idle", detail: "wakes with the agent" };
    case "error":
      return { label: "Error", chipClass: "chip-error", detail: reasonText("error", browser.reason, "browser pod failed") };
    default:
      return null;
  }
}
