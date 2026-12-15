"use client";

import { useParams } from "next/navigation";
import { SquadAgentCreation } from "../../../../components/SquadAgentCreation";
import { AgentSetupChip, AgentTilesGrid } from "../../../../components/AgentTiles";
import styles from "../../../../components/AgentTiles.module.css";
import { EntityRow } from "../../../../components/EntityRow";
import { Loading } from "../../../../components/Loading";
import { StatusChip } from "../../../../components/StatusChip";
import { RuntimePresence } from "../../../../components/RuntimePresence";
import { BrowserStateChip } from "../../../../components/BrowserStateChip";
import { useApi } from "../../../../lib/useApi";
import { agentStatus } from "../../../../lib/status";
import { agentNeedsSetup, findModelById, modelLabel } from "../../../../lib/agentLlm";
import { orText } from "../../../../lib/format";
import type { AIModel } from "../../../../lib/aimodels";
import type { Agent } from "../../../../lib/api";

function agentMeta(agent: Agent, models: AIModel[] | null | undefined): string {
  const role = orText(agent.role, "No role set");
  if (!agent.ai_model_id) return role;
  // The current user's model grants may differ from the owner's.
  const model = findModelById(models ?? [], agent.ai_model_id);
  return `${role} · ${model ? modelLabel(model) : "Model assigned"}`;
}

export default function SquadAgentsPage() {
  const params = useParams<{ id: string }>();
  const squadId = String(params?.id ?? "");
  const agents = useApi<Agent[]>(`/squads/${squadId}/agents`, 15000);
  const myModels = useApi<AIModel[]>("/models/me", 60000);
  const items = agents.data || [];

  return (
    <>
      <SquadAgentCreation squadId={squadId} agents={items} empty={!!agents.data && items.length === 0} onCreated={agents.refresh} standalone />
      {agents.error ? <div className="notice error">{agents.error}</div> : null}
      {agents.loading && !agents.data && <Loading block>Loading agents…</Loading>}
      {items.some((agent) => agent.reports_to_agent_id) ? (
        <AgentTilesGrid agents={items} />
      ) : items.length > 0 && (
        <div className={`entity-list ${styles.agentList}`}>
          {items.map((agent) => (
            <EntityRow
              key={agent.id}
              href={`/squads/${squadId}/agents/${agent.id}`}
              title={agent.name}
              meta={agentMeta(agent, myModels.data)}
              side={
                <>
                  <span className="agent-row-status">
                    <RuntimePresence agent={agent} />
                    <StatusChip status={agentStatus(agent)} />
                  </span>
                  {agentNeedsSetup(agent) && <AgentSetupChip />}
                </>
              }
              trailing={<BrowserStateChip browser={agent.browser} prefix="Browser" />}
            />
          ))}
        </div>
      )}
    </>
  );
}
