"use client";

import dynamic from "next/dynamic";
import { useState } from "react";
import { apiGet, apiPut, type AIProvider } from "../lib/api";
import { findModelById, selectableModels } from "../lib/agentLlm";
import { grantedModelIds, isPlatformAdmin, type AIModel } from "../lib/aimodels";
import { useAuth } from "../lib/auth";
import { useApi } from "../lib/useApi";
import { Loading } from "./Loading";
import { Select } from "./Select";
import styles from "./AgentModelSetup.module.css";

const ProviderModal = dynamic(() => import("./ModelRegistration").then((m) => m.ProviderModal), {
  loading: () => <Loading>Loading provider form…</Loading>,
});
const AIModelModal = dynamic(() => import("./ModelRegistration").then((m) => m.AIModelModal), {
  loading: () => <Loading>Loading model form…</Loading>,
});

export type AgentModelAccess = {
  status: "loading" | "error" | "provider" | "model" | "grant" | "ready";
  isAdmin: boolean;
  models: AIModel[];
  providers: AIProvider[];
  catalog: AIModel[];
  error: string;
  checkState: "idle" | "checking" | "checked";
  refresh: () => void;
};

// Both the dashboard shortcut and the agent panel lead to the same step.
export function modelGuidance(access: AgentModelAccess) {
  if (access.status === "ready") return null;
  if (access.status === "loading") {
    return { title: "Checking model access…", hint: "", label: "", retry: false };
  }
  if (access.status === "error") {
    return {
      title: "Couldn’t check model access",
      hint: access.error || "Try again to load your available models.",
      label: access.checkState === "checking" ? "Retrying…" : "Try again",
      retry: true,
    };
  }
  if (!access.isAdmin) {
    return {
      title: access.checkState === "checked" ? "No model access yet" : "No AI model available",
      hint: "Ask your platform admin for model access to enable chat and tasks.",
      label: access.checkState === "checking" ? "Checking access…" : "Check access",
      retry: true,
    };
  }
  if (access.status === "provider") {
    return {
      title: "Connect AI now or later",
      hint: "You can create this agent now. Connect a provider and choose a model before chatting or assigning tasks.",
      label: "Connect provider",
      retry: false,
    };
  }
  if (access.status === "model") {
    const provider = access.providers.length === 1 ? access.providers[0].name : "a connected provider";
    return {
      title: "Choose an AI model",
      hint: `Choose a model from ${provider} now or after creating the agent to enable chat and tasks.`,
      label: "Select model",
      retry: false,
    };
  }
  return {
    title: "Grant yourself model access",
    hint: "You can create this agent now. Grant yourself access to a model to enable chat and tasks.",
    label: "Manage access",
    retry: false,
  };
}

// Only look up administrative prerequisites when the agent owner has no
// usable models. A failed fetch must never be interpreted as a missing grant.
export function useAgentModelAccess(enabled = true): AgentModelAccess {
  const { user } = useAuth();
  const [checkState, setCheckState] = useState<AgentModelAccess["checkState"]>("idle");
  const isAdmin = isPlatformAdmin(user?.role);
  const grants = useApi<AIModel[]>(enabled ? "/models/me" : "", 60000, { resetOnPathChange: true });
  const models = selectableModels(grants.data ?? []);
  const checkSetup = enabled && isAdmin && !grants.loading && !grants.error && !models.length;
  const providers = useApi<AIProvider[]>(checkSetup ? "/registry/ai-providers" : "", 0, { resetOnPathChange: true });
  const registered = useApi<AIModel[]>(checkSetup ? "/ai-models?status=active" : "", 0, { resetOnPathChange: true });
  const activeProviders = (providers.data ?? []).filter((provider) => provider.status === "active");
  const catalog = selectableModels(registered.data ?? []).filter((model) =>
    activeProviders.some((provider) => provider.id === model.provider_id),
  );
  const error = grants.error || (checkSetup && (providers.error || registered.error)) || "";
  let status: AgentModelAccess["status"] = "grant";
  if (!enabled || !user || grants.loading) status = "loading";
  else if (error) status = "error";
  else if (models.length) status = "ready";
  else if (checkSetup && (providers.loading || registered.loading)) status = "loading";
  else if (checkSetup && !activeProviders.length) status = "provider";
  else if (checkSetup && !catalog.length) status = "model";

  async function refresh() {
    if (checkState === "checking") return;
    setCheckState("checking");
    await Promise.all([
      grants.refreshAsync(),
      ...(checkSetup ? [providers.refreshAsync(), registered.refreshAsync()] : []),
    ]);
    setCheckState("checked");
  }
  return { status, isAdmin, models, providers: activeProviders, catalog, error, checkState, refresh };
}

type SetupProps = {
  readonly access: AgentModelAccess;
  readonly onBack: () => void;
  readonly onReady: (model: AIModel) => void | Promise<void>;
  readonly onBusyChange?: (busy: boolean) => void;
};

export function AgentModelSetup({ access, onBack, onReady, onBusyChange }: SetupProps) {
  if (access.status === "loading") return <Loading>Checking model access…</Loading>;
  const guidance = modelGuidance(access);
  if (guidance?.retry) {
    return (
      <div className={`modal-form ${styles.setup}`}>
        <h3 role={access.status === "error" ? "alert" : "status"}>{guidance.title}</h3>
        <p>{guidance.hint}</p>
        <div className="modal-foot">
          <button type="button" className="btn" onClick={onBack}>Back to agent</button>
          <button type="button" className="btn btn-primary" onClick={access.refresh} disabled={access.checkState === "checking"}>
            {access.checkState === "checking" ? <Loading>{guidance.label}</Loading> : guidance.label}
          </button>
        </div>
      </div>
    );
  }
  return <SetupSteps access={access} onBack={onBack} onReady={onReady} onBusyChange={onBusyChange} />;
}

function SetupSteps({ access, onBack, onReady, onBusyChange }: SetupProps) {
  const { token, user } = useAuth();
  const [provider, setProvider] = useState<AIProvider | null>(null);
  const [createdModel, setCreatedModel] = useState<AIModel | null>(null);
  const [modelId, setModelId] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const providers = provider
    ? [provider, ...access.providers.filter((item) => item.id !== provider.id)]
    : access.providers;
  const choices = createdModel ? [createdModel] : access.models.length ? access.models : access.catalog;
  const selected = findModelById(choices, modelId) ?? choices[0];
  const hasGrant = Boolean(findModelById(access.models, selected?.id));

  async function useModel() {
    if (!user || !selected || busy || (!hasGrant && !access.isAdmin)) return;
    setError("");
    setBusy(true);
    onBusyChange?.(true);
    try {
      if (hasGrant) {
        await onReady(selected);
        return;
      }
      // PUT replaces the entire grant set. Read it at click time, including
      // deprecated grants omitted by /models/me, and only add the chosen ID.
      const path = `/users/${user.id}/models`;
      const ids = grantedModelIds(await apiGet<AIModel[]>(path, token));
      if (!ids.includes(selected.id)) {
        await apiPut(path, token, { model_ids: [...ids, selected.id] });
      }
      const active = await apiGet<AIModel[]>("/models/me", token);
      const granted = findModelById(selectableModels(active), selected.id);
      if (!granted) throw new Error("This model is unavailable. Check its status under Settings → AI Models.");
      await onReady(granted);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Could not confirm model access. Please try again.");
    } finally {
      setBusy(false);
      onBusyChange?.(false);
    }
  }

  if (!selected && !providers.length) {
    return (
      <div className={styles.setup}>
        <h3>Connect a provider</h3>
        <p>Register the service that will run your model. You’ll choose a model next.</p>
        <ProviderModal
          inline
          provider={null}
          onClose={onBack}
          onBusyChange={onBusyChange}
          onSaved={(_, created) => {
            if (created) setProvider(created);
            else access.refresh();
          }}
        />
      </div>
    );
  }
  if (!selected) {
    return (
      <div className={styles.setup}>
        <h3>Register a model</h3>
        <p>Choose a model from your provider. Use “Fetch from provider” to fill in available pricing and context details.</p>
        <AIModelModal
          inline
          model={null}
          providers={providers}
          initialProviderId={provider?.id ?? (providers.length === 1 ? providers[0].id : "")}
          onClose={onBack}
          onBusyChange={onBusyChange}
          onSaved={setCreatedModel}
        />
      </div>
    );
  }
  return (
    <div className={`modal-form ${styles.setup}`}>
      <h3>{hasGrant ? "Choose your model" : "Grant yourself model access"}</h3>
      {!hasGrant && <p>This adds the model to your account ({user?.name || user?.email}) for use across your squads.</p>}
      <label className="field">
        <span>AI model</span>
        <Select
          value={selected.id}
          onChange={setModelId}
          disabled={busy}
          options={choices.map((model) => ({
            value: model.id,
            label: model.display_name || model.model_name,
            group: providers.find((item) => item.id === model.provider_id)?.name,
          }))}
        />
      </label>
      {error && <div className="notice error" role="alert">{error}</div>}
      <div className="modal-foot">
        <button type="button" className="btn" disabled={busy} onClick={onBack}>Back to agent</button>
        <button type="button" className="btn btn-primary" disabled={busy} onClick={useModel}>
          {busy ? <Loading>Connecting…</Loading> : hasGrant ? "Use model" : "Grant access and use model"}
        </button>
      </div>
    </div>
  );
}
