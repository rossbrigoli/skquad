"use client";

import { useState } from "react";
import { agentNeedsSetup, buildBindingPayload } from "../lib/agentLlm";
import type { AIModel } from "../lib/aimodels";
import { apiGet, apiPatch, apiPost, type Agent } from "../lib/api";
import { useAuth } from "../lib/auth";
import { useCreationPanel } from "../lib/useCreationPanel";
import { Loading } from "./Loading";
import { AgentModelSetup, useAgentModelAccess } from "./AgentModelSetup";
import { Modal } from "./Modal";
import "./creation-panel.css";
import styles from "./AgentSetupNotice.module.css";

type SetupProps = {
  readonly agent: Agent;
  readonly isOwner: boolean;
  readonly onChanged: () => void;
};

// Bindings use the squad owner's grants. A visiting admin's own models
// cannot stand in for those grants.
export function AgentSetupNotice({ agent, isOwner, onChanged }: SetupProps) {
  if (!agentNeedsSetup(agent)) return null;
  if (!isOwner) {
    return (
      <div className={`notice warn ${styles.notice}`}>
        <div>
          <strong>Setup needed</strong>
          <p>Ask the squad owner to finish setup before this agent can respond or run tasks.</p>
        </div>
      </div>
    );
  }
  return <OwnerSetup key={agent.id} agent={agent} onChanged={onChanged} />;
}

function OwnerSetup({ agent, onChanged }: Omit<SetupProps, "isOwner">) {
  const { token } = useAuth();
  const panel = useCreationPanel("connectModel");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [stage, setStage] = useState<"initial" | "retry" | "done">("initial");
  const needsModel = !agent.ai_model_id && stage === "initial";
  const access = useAgentModelAccess(panel.open && needsModel);
  const path = `/agents/${agent.id}`;

  async function connect(model: AIModel) {
    // A rejected PATCH stays in the picker so the owner can correct it.
    const binding = buildBindingPayload(model.id, agent.fallback_ai_model_id);
    try {
      const updated = await apiPatch<Agent>(path, token, binding);
      await finishSetup(updated);
    } catch (err) {
      // A preceding model grant may already have succeeded.
      if (access.status !== "ready") {
        access.refresh();
        onChanged();
      }
      throw err;
    }
  }

  async function finishSetup(updated?: Agent) {
    setBusy(true);
    setError("");
    try {
      // PATCH updates an existing identity's key but never creates an
      // identity. Re-read before retrying in case a previous POST succeeded.
      const current = updated ?? await apiGet<Agent>(path, token);
      if (!current.ai_model_id) {
        setStage("initial");
        return;
      }
      if (!current.identity_id && !agent.identity_id) {
        await apiPost(`${path}/identity`, token, {});
      }
      setStage("done");
    } catch (err) {
      setStage("retry");
      setError(err instanceof Error ? err.message : "Couldn’t finish agent setup.");
    } finally {
      setBusy(false);
      panel.close();
      onChanged();
    }
  }

  if (stage === "done") return null;
  const finishLabel = stage === "retry" ? "Retry setup" : "Finish setup";
  const action = needsModel ? "Connect AI" : finishLabel;
  return (
    <>
      <div className={`notice warn ${styles.notice}`}>
        <div>
          <strong>Setup needed</strong>
          <p>
            {needsModel
              ? "Connect an AI model so this agent can respond and run tasks."
              : "Your model is connected. Finish setup to let this agent respond and run tasks."}
          </p>
          {error && <p className="notice error" role="alert">{error}</p>}
        </div>
        <button
          type="button"
          className="btn btn-primary"
          disabled={busy}
          onClick={needsModel ? panel.show : () => finishSetup()}
        >
          {busy && !panel.open ? <Loading>Connecting…</Loading> : action}
        </button>
      </div>
      {panel.open && needsModel && (
        <Modal title="Connect AI" subtitle={agent.name} wider panel onClose={() => { if (!busy) panel.close(); }}>
          <div className="agent-model-setup">
            <AgentModelSetup access={access} onReady={connect} onBack={panel.close} onBusyChange={setBusy} />
          </div>
        </Modal>
      )}
    </>
  );
}
