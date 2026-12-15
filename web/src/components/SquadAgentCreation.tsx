"use client";

import Link from "next/link";
import { useState } from "react";
import { apiPost, type Agent, type Squad } from "../lib/api";
import { agentDraftKey, readAgentDraft, writeAgentDraft, type AgentDraft } from "../lib/agentDraft";
import { parseAgentFlavors, type AgentFlavorsPayload } from "../lib/agentFlavors";
import { isPlatformAdmin } from "../lib/aimodels";
import { useAuth } from "../lib/auth";
import { agentHref } from "../lib/menu";
import { useApi } from "../lib/useApi";
import { useCreationPanel } from "../lib/useCreationPanel";
import { AgentFormModal } from "./AgentForm";
import { AgentSetupChip } from "./AgentTiles";
import { useAgentModelAccess } from "./AgentModelSetup";
import { EmptyState } from "./EmptyState";
import { IconRobot } from "./icons";
import styles from "./SquadAgentCreation.module.css";

type CreationProps = {
  readonly squadId: string;
  readonly agents: readonly Agent[];
  readonly empty: boolean;
  readonly onCreated: () => void;
  readonly standalone?: boolean;
};

// Overview and the legacy agents list use the same ownership rule and flow.
export function SquadAgentCreation(props: CreationProps) {
  const { user } = useAuth();
  const squads = useApi<Squad[]>(isPlatformAdmin(user?.role) ? "/squads?all=true" : "/squads");
  const squad = squads.data?.find((item) => item.id === props.squadId);
  if (squads.error) return <div className="notice error">{squads.error}</div>;
  if (!user || !squad) return null;
  if (squad.owner_id !== user.id) {
    return props.empty ? (
      <EmptyState title="No agents yet" hint="The squad owner can add the first agent." />
    ) : <AgentHeading standalone={props.standalone} />;
  }
  const draftKey = agentDraftKey(user.id, squad.id);
  return <OwnerActions key={draftKey} {...props} squadName={squad.name} draftKey={draftKey} />;
}

function AgentHeading({ standalone, children }: { readonly standalone?: boolean; readonly children?: React.ReactNode }) {
  return (
    <div className={`section-head ${styles.heading}`}>
      {standalone ? <h1 className="page-title">Agents</h1> : <h2>Agents</h2>}
      {children}
    </div>
  );
}

function OwnerActions({ squadId, squadName, agents, draftKey, empty, onCreated, standalone }: CreationProps & {
  readonly squadName: string;
  readonly draftKey: string;
}) {
  const { token } = useAuth();
  const panel = useCreationPanel("newAgent");
  const access = useAgentModelAccess(panel.open);
  const flavors = useApi<AgentFlavorsPayload>(panel.open ? "/agent-flavors" : "");
  const [draft, setDraft] = useState(() => readAgentDraft(draftKey));
  const [created, setCreated] = useState<Agent>();

  function saveDraft(value?: AgentDraft) {
    writeAgentDraft(draftKey, value);
    setDraft(value);
  }

  const first = empty && !created;
  const actions = (
    <div className={styles.actions}>
      {draft && (
        <button type="button" className="btn" onClick={() => saveDraft()}>Discard draft</button>
      )}
      <button type="button" className="btn btn-primary" onClick={panel.show}>
        {draft ? "Resume draft" : first ? "+ Add first agent" : "+ New agent"}
      </button>
    </div>
  );

  return (
    <>
      {first ? (
        <div className={`card ${styles.welcome}`}>
          <span className={styles.icon}><IconRobot size={30} /></span>
          <div>
            <h2>{draft ? "Finish your agent" : "Add your first agent"}</h2>
            <p>{draft ? `Your draft for ${draft.name.trim() || "an unnamed agent"} is saved in this tab.` : "Give your agent a name, a role and instructions. You can connect AI now or later."}</p>
          </div>
          {actions}
        </div>
      ) : <AgentHeading standalone={standalone}>{actions}</AgentHeading>}
      {created && (
        <div className={`card ${styles.success}`} role="status">
          <div>
            <strong>{created.name} joined {squadName}</strong>
            {!created.ai_model_id && <p><AgentSetupChip /> Chat and tasks are off.</p>}
          </div>
          <div className={styles.actions}>
            <Link className="btn" href={agentHref(squadId, created.id)}>Open agent</Link>
            {created.ai_model_id ? (
              <Link className="btn btn-primary" href={`/squads/${squadId}/board?assign=${created.id}`}>Assign first task</Link>
            ) : (
              <Link className="btn btn-primary" href={`${agentHref(squadId, created.id)}?connectModel=1`}>Connect AI</Link>
            )}
          </div>
        </div>
      )}
      {panel.open && (
        <AgentFormModal
          title="New agent"
          squadName={squadName}
          agents={agents}
          submitLabel="Create agent"
          access={access}
          startWithModel={panel.value === "model"}
          draft={draft}
          onSaveDraft={saveDraft}
          flavors={parseAgentFlavors(flavors.data)}
          onClose={panel.close}
          onSubmit={async (values) => {
            const agent = await apiPost<Agent>(`/squads/${squadId}/agents`, token, values);
            saveDraft();
            setCreated(agent);
            panel.close();
            onCreated();
          }}
        />
      )}
    </>
  );
}
