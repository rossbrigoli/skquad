"use client";

import { useState } from "react";
import { useParams } from "next/navigation";
import { AgentFormModal } from "../../../../components/AgentForm";
import { AuthGate } from "../../../../components/AuthGate";
import { AppShell } from "../../../../components/AppShell";
import { EmptyState } from "../../../../components/EmptyState";
import { EntityRow } from "../../../../components/EntityRow";
import { StatusChip } from "../../../../components/StatusChip";
import { RuntimePresence } from "../../../../components/RuntimePresence";
import { BrowserStateChip } from "../../../../components/BrowserStateChip";
import { useApi } from "../../../../lib/useApi";
import { useAuth } from "../../../../lib/auth";
import { apiPost } from "../../../../lib/api";
import { agentStatus } from "../../../../lib/status";
import { findModelById, modelLabel } from "../../../../lib/agentLlm";
import { parseAgentFlavors, type AgentFlavorsPayload } from "../../../../lib/agentFlavors";
import type { AIModel } from "../../../../lib/aimodels";
import type { Agent } from "../../../../lib/api";

// boundModelName renders the agent's bound primary model for the list row.
// WP8 step-4: the legacy default_model text is no longer shown anywhere.
function boundModelName(models: AIModel[] | null | undefined, aiModelId: string | undefined): string {
  const m = findModelById(models || [], aiModelId);
  return m ? modelLabel(m) : "no model bound — set in LLM tab";
}

export default function SquadAgentsPage() {
  const params = useParams<{ id: string }>();
  const squadId = String(params?.id ?? "");
  const { token } = useAuth();
  const agents = useApi<Agent[]>(`/squads/${squadId}/agents`, 15000);
  const myModels = useApi<AIModel[]>("/models/me", 60000);
  // S-294: selectable flavors for the create dialog (base-only fallback
  // until the endpoint answers).
  const flavors = useApi<AgentFlavorsPayload>("/agent-flavors");
  const [creating, setCreating] = useState(false);
  const items = agents.data || [];

  return (
    <AuthGate>
      <AppShell>
        <div className="section-head">
          <h1 className="page-title" style={{ margin: 0 }}>
            Agents
          </h1>
          <button type="button" className="btn btn-primary" onClick={() => setCreating(true)}>
            + New agent
          </button>
        </div>
        {agents.error ? <div className="notice error">{agents.error}</div> : null}
        {!agents.loading && items.length === 0 ? (
          <EmptyState
            title="No agents in this squad"
            hint="Agents pick up assigned tasks, scale to zero when idle, and can be talked to directly."
            action={
              <button type="button" className="btn btn-primary" onClick={() => setCreating(true)}>
                + Add your first agent
              </button>
            }
          />
        ) : (
          <div className="entity-list">
            {items.map((agent) => (
              <EntityRow
                key={agent.id}
                href={`/squads/${squadId}/agents/${agent.id}`}
                title={agent.name}
                meta={`${agent.role ?? "no role"} · ${boundModelName(myModels.data, agent.ai_model_id)}`}
                side={
                  <span className="agent-row-status">
                    <RuntimePresence agent={agent} />
                    <StatusChip status={agentStatus(agent)} />
                  </span>
                }
                trailing={<BrowserStateChip browser={agent.browser} prefix="Browser" />}
              />
            ))}
          </div>
        )}
        {creating ? (
          <AgentFormModal
            title="New agent"
            submitLabel="Create agent"
            models={myModels.data ?? []}
            modelsLoading={myModels.loading}
            flavors={parseAgentFlavors(flavors.data)}
            onClose={() => setCreating(false)}
            onSubmit={async (values) => {
              await apiPost<Agent>(`/squads/${squadId}/agents`, token, values);
              setCreating(false);
              agents.refresh();
            }}
          />
        ) : null}
      </AppShell>
    </AuthGate>
  );
}
