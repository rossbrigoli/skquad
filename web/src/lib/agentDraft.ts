import { agentFlavorOf } from "./agentFlavors";
import { DEFAULT_AGENT_STORAGE_SIZE } from "./agentStorage";
import type { Agent } from "./api";

export function agentFormInitials(initial?: Partial<Agent>) {
  return {
    name: initial?.name ?? "",
    aiModelId: initial?.ai_model_id ?? "",
    reportsToAgentId: initial?.reports_to_agent_id ?? "",
    // S-294: flavor picker — name only; the server resolves the image.
    flavor: agentFlavorOf(initial),
    role: initial?.role ?? "",
    systemPrompt: initial?.system_prompt ?? "",
    // S-183: empty = follow the platform idle scale-to-zero setting (0).
    idleTimeout: initial?.idle_timeout_sec ? String(initial.idle_timeout_sec) : "",
    storageEnabled: initial?.storage_enabled ?? false,
    storageSize: initial?.storage_size || DEFAULT_AGENT_STORAGE_SIZE,
  };
}

export type AgentDraft = ReturnType<typeof agentFormInitials>;

const defaults = agentFormInitials();
const fields = Object.keys(defaults) as (keyof AgentDraft)[];

export function hasDraftChanges(form: AgentDraft) {
  return fields.some((key) => form[key] !== defaults[key]);
}

// One draft per owner, squad and tab. Only the agent fields are stored,
// never provider registration details or credentials.
export function agentDraftKey(ownerId: string, squadId: string) {
  return `skquad:agent-draft:${ownerId}:${squadId}`;
}

export function readAgentDraft(key: string): AgentDraft | undefined {
  try {
    const value = JSON.parse(sessionStorage.getItem(key) ?? "null");
    // A draft saved before reporting lines were available has no manager.
    if (value && typeof value === "object" && !("reportsToAgentId" in value)) value.reportsToAgentId = "";
    if (value && fields.every((field) => typeof value[field] === typeof defaults[field])) {
      return value;
    }
  } catch {
    // Storage may be unavailable or the draft may predate a schema change.
  }
}

export function writeAgentDraft(key: string, draft?: AgentDraft) {
  try {
    if (draft) sessionStorage.setItem(key, JSON.stringify(draft));
    else sessionStorage.removeItem(key);
  } catch {
    // The squad page can still keep the draft in memory.
  }
}
