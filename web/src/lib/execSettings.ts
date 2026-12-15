import { apiGet, apiPut } from "./api";

// ADR-0028 (S-457): the agent's exec risk tier and allowed commands
// (GET/PUT /agents/{id}/exec-settings, owner-only). The control plane
// validates; this module only reads, writes and explains.

export type ExecTier = "low" | "medium" | "high";

export const EXEC_TIERS: readonly ExecTier[] = ["low", "medium", "high"];

export type ExecSettingsView = {
  readonly tier: ExecTier;
  readonly allowedCommands: readonly string[];
  // The platform floor ("" when the admin set none).
  readonly minTier: ExecTier | "";
  // What the runtime enforces: the tier raised to the floor.
  readonly effectiveTier: ExecTier;
  readonly execGranted: boolean;
  readonly warnings: readonly string[];
  readonly etag: string;
};

export const EXEC_TIER_LABEL: Record<ExecTier, string> = {
  low: "Low",
  medium: "Medium",
  high: "High",
};

export const EXEC_TIER_HELP: Record<ExecTier, string> = {
  low: "Runs any command through a shell. Only the platform's blocked patterns stop a command.",
  medium:
    "Runs only the commands listed below, one at a time and without a shell (no pipes, redirects or variables). Anything else is refused.",
  high: "Runs the commands listed below. Anything else waits for your approval in the Inbox before it runs.",
};

function isTier(v: unknown): v is ExecTier {
  return v === "low" || v === "medium" || v === "high";
}

function strings(v: unknown): string[] {
  return Array.isArray(v) ? v.filter((s): s is string => typeof s === "string") : [];
}

export function parseExecSettingsView(raw: unknown): ExecSettingsView {
  const o = raw && typeof raw === "object" ? (raw as Record<string, unknown>) : {};
  const tier = isTier(o.tier) ? o.tier : "low";
  return {
    tier,
    allowedCommands: strings(o.allowed_commands),
    minTier: isTier(o.min_tier) ? o.min_tier : "",
    effectiveTier: isTier(o.effective_tier) ? o.effective_tier : tier,
    execGranted: o.exec_granted === true,
    warnings: strings(o.warnings),
    etag: typeof o.etag === "string" ? o.etag : "",
  };
}

function execSettingsPath(agentId: string): string {
  return `/agents/${encodeURIComponent(agentId)}/exec-settings`;
}

export async function readExecSettings(agentId: string, token: string): Promise<ExecSettingsView> {
  return parseExecSettingsView(await apiGet<unknown>(execSettingsPath(agentId), token));
}

export async function writeExecSettings(
  agentId: string,
  token: string,
  etag: string,
  tier: ExecTier,
  allowedCommands: readonly string[],
): Promise<ExecSettingsView> {
  const raw = await apiPut<unknown>(
    execSettingsPath(agentId),
    token,
    { tier, allowed_commands: allowedCommands },
    { headers: { "If-Match": `"${etag}"` } },
  );
  return parseExecSettingsView(raw);
}

// One command per line; blank lines dropped, spaces collapsed (the
// control plane does the same, and drops duplicates).
export function commandsFromText(text: string): string[] {
  return text
    .split("\n")
    .map((line) => line.trim().split(/\s+/).join(" "))
    .filter((line) => line !== "");
}

export function commandsToText(commands: readonly string[]): string {
  return commands.join("\n");
}

const TIER_RANK: Record<ExecTier, number> = { low: 0, medium: 1, high: 2 };

// Whether `tier` is below the platform floor (the PUT refuses it).
export function belowFloor(tier: ExecTier, minTier: ExecTier | ""): boolean {
  return minTier !== "" && TIER_RANK[tier] < TIER_RANK[minTier];
}

// The control plane's warnings, in the UI's words where it knows them.
export function warningText(w: string): string {
  if (w.startsWith("allowed_commands is empty: at tier medium")) {
    return "No commands are listed, so at Medium every command is refused.";
  }
  if (w.startsWith("allowed_commands is empty: at tier high")) {
    return "No commands are listed, so at High every command waits for your approval.";
  }
  if (w.startsWith("allowed_commands has no effect at tier low")) {
    return "The list has no effect at Low: every command the platform does not block runs.";
  }
  const m = /^allowed command "(.*)" (runs code from .*)$/.exec(w);
  if (m) return `"${m[1]}" ${m[2]}.`;
  return w;
}

// The disclosure's one-line summary.
export function execSettingsSummary(view: ExecSettingsView | null, error: string): string {
  if (error) return "Could not load";
  if (!view) return "";
  const n = view.allowedCommands.length;
  const noun = n === 1 ? "command" : "commands";
  const listed = view.effectiveTier === "low" ? "" : ` · ${n} ${noun}`;
  const off = view.execGranted ? "" : " · exec not granted";
  return `${EXEC_TIER_LABEL[view.effectiveTier]}${listed}${off}`;
}

function statusOf(err: unknown): number {
  const status = err && typeof err === "object" ? (err as { status?: unknown }).status : undefined;
  return typeof status === "number" ? status : 0;
}

export function execSettingsErrorText(err: unknown): string {
  const msg = err instanceof Error && err.message ? err.message : "request failed";
  switch (statusOf(err)) {
    case 400:
      return `Not saved: ${msg}.`;
    case 403:
      return "Only the squad owner can change this agent's command access.";
    case 412:
      return "Someone changed these settings while you were editing. The latest version was loaded and your edits were kept: check them and save again.";
    case 428:
      return `Not saved: the control plane needs the settings' version (${msg}).`;
    default:
      return `Not saved: ${msg}.`;
  }
}

export { statusOf as execSettingsStatus };
