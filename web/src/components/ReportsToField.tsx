import { agentNeedsSetup } from "../lib/agentLlm";
import type { Agent } from "../lib/api";
import type { BuiltinGrantTool } from "../lib/builtinGrants";
import { Select } from "./Select";

// A manager cannot be the agent itself or anyone below it in this squad.
// Walk the subtree once, including indirect reports and guarding stale cycles.
export function managerChoices(agents: readonly Agent[], current?: Agent) {
  const squad = current ? agents.filter((a) => a.squad_id === current.squad_id) : agents;
  const reports = new Map<string, string[]>();
  for (const agent of squad) {
    if (!agent.reports_to_agent_id) continue;
    const children = reports.get(agent.reports_to_agent_id) ?? [];
    children.push(agent.id);
    reports.set(agent.reports_to_agent_id, children);
  }
  const excluded = new Set(current ? [current.id] : []);
  for (const id of excluded) {
    for (const child of reports.get(id) ?? []) excluded.add(child);
  }
  return squad.filter((agent) => !excluded.has(agent.id)).sort((a, b) => a.name.localeCompare(b.name));
}

function managerHint(manager: Agent | undefined, messaging?: BuiltinGrantTool) {
  if (!manager) return "Choose who this agent can ask about unclear tasks.";
  if (agentNeedsSetup(manager)) {
    return `Finish AI setup for ${manager.name} so they can answer questions.`;
  }
  if (messaging && !messaging.enabled) {
    return "Agent messaging is disabled. Ask a platform admin to enable send_message so this agent can ask for clarification.";
  }
  if (messaging && !messaging.granted) {
    return "Grant send_message under Built-in tools so this agent can ask its manager for clarification.";
  }
  return "With AI and messaging enabled, this agent can ask its manager to clarify tasks.";
}

export function ReportsToField({
  choices,
  value,
  messaging,
  onChange,
}: {
  readonly choices: readonly Agent[];
  readonly value: string;
  readonly messaging?: BuiltinGrantTool;
  readonly onChange: (id: string) => void;
}) {
  const manager = choices.find((agent) => agent.id === value);
  const unavailable = !!value && !manager;
  return (
    <label className="field">
      <span>Reports to <small>(optional)</small></span>
      <Select
        aria-label="Reports to"
        value={value}
        disabled={!choices.length && !value}
        onChange={onChange}
        options={[
          { value: "", label: "No manager" },
          ...(unavailable ? [{ value, label: "Manager unavailable", disabled: true }] : []),
          ...choices.map((agent) => ({ value: agent.id, label: agent.name })),
        ]}
      />
      {unavailable ? (
        <span className="notice error" role="alert">Choose another manager or select No manager.</span>
      ) : (
        <span className="field-hint" aria-live="polite">
          {choices.length ? managerHint(manager, messaging) : "No other eligible agents in this squad."}
        </span>
      )}
    </label>
  );
}
