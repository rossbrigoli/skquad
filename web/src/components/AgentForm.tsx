"use client";

import { useState } from "react";
import { Loading } from "./Loading";
import { Modal, ModalForm } from "./Modal";
import { TokenMeter } from "./TokenMeter";
import { PromptTemplatePicker } from "./PromptTemplatePicker";
import { usePromptValidation } from "../lib/usePromptValidation";
import { promptUserMessage, saveBlockedByValidation, type PromptValidateResponse } from "../lib/prompt";
import type { Agent } from "../lib/api";
import type { AIModel } from "../lib/aimodels";
import { findModelById, modelLabel, selectableModels } from "../lib/agentLlm";
import {
  FALLBACK_AGENT_FLAVORS,
  flavorLabel,
  type AgentFlavor,
} from "../lib/agentFlavors";
import {
  STORAGE_PRESETS,
  isValidStorageSize,
} from "../lib/agentStorage";
import { agentFormInitials, hasDraftChanges, type AgentDraft } from "../lib/agentDraft";
import { AgentModelSetup, modelGuidance, type AgentModelAccess } from "./AgentModelSetup";
import { managerChoices, ReportsToField } from "./ReportsToField";
import { IconAudit, IconBoard, IconCloud, IconKey, IconPencil, IconRefresh, IconRobot, IconSettings } from "./icons";
import { Select } from "./Select";
import "./creation-panel.css";

// WP8 step-4 cutover: the legacy default_provider_id / default_model
// fields are gone from this form. Model binding is done exclusively via
// the ai_models registry — but S-170 moved the PRIMARY model choice back
// into creation: picking it here lets the control plane auto-provision
// the agent's runtime identity in the same step (no "Provision Identity"
// button afterwards). Fallback stays a post-creation concern (LLM model
// section on the agent screen).
//
// S-138 adds durable workspace storage: owners choose whether the agent
// gets a persistent PVC and how large. storageClass is platform-admin
// only and deliberately not exposed here.
export type AgentFormValues = {
  name: string;
  role: string;
  reports_to_agent_id?: string;
  system_prompt: string;
  idle_timeout_sec: number;
  storage_enabled: boolean;
  storage_size: string;
  ai_model_id?: string;
  // S-294: toolchain flavor name; "base" = the platform default image.
  flavor: string;
};

const roles = [
  { name: "Developer", icon: IconRobot, prompt: "Implement the requested changes using the project’s conventions. Run relevant tests and summarize what changed." },
  { name: "Reviewer", icon: IconAudit, prompt: "Review changes for bugs, regressions and missing tests. Prioritize findings by impact and suggest specific fixes." },
  { name: "Planner", icon: IconBoard, prompt: "Turn the goal into a sequence of small tasks. Identify dependencies, open questions and acceptance criteria for each task." },
  { name: "Custom", icon: IconPencil, prompt: "" },
];

type DraftFields = {
  readonly form: AgentDraft;
  readonly change: (patch: Partial<AgentDraft>) => void;
};

function AgentRole({ form, change }: DraftFields) {
  const [custom, setCustom] = useState(() => !roles.some((role) => role.prompt && role.name === form.role));
  const [customRole, setCustomRole] = useState(custom ? form.role : "");

  function choose(role: typeof roles[number]) {
    const isCustom = !role.prompt;
    if (custom) setCustomRole(form.role);
    setCustom(isCustom);
    // A preset can replace another preset, but never overwrite a user's edits.
    const untouched = roles.some((item) => item.prompt === form.systemPrompt);
    change({
      role: isCustom ? (custom ? form.role : customRole) : role.name,
      systemPrompt: untouched ? role.prompt : form.systemPrompt,
    });
  }

  return (
    <div className="field" role="group" aria-label="Role">
      <span>Role <small>(optional)</small></span>
      <div className="agent-role-options">
        {roles.map((role) => (
          <button
            type="button"
            className="btn"
            key={role.name}
            aria-pressed={custom ? !role.prompt : role.name === form.role}
            onClick={() => choose(role)}
          >
            <role.icon size={18} />
            {role.name}
          </button>
        ))}
      </div>
      {custom && (
        <input
          aria-label="Custom role"
          value={form.role}
          onChange={(e) => change({ role: e.target.value })}
          placeholder="e.g. implementer"
        />
      )}
    </div>
  );
}

function AdvancedSettings({ form, change, flavors }: DraftFields & { readonly flavors?: AgentFlavor[] }) {
  const { flavor, idleTimeout, storageEnabled, storageSize } = form;
  return (
    <details className="agent-advanced">
      <summary>
        <IconSettings size={17} /> Advanced settings
        {storageEnabled && !isValidStorageSize(storageSize) && <span role="alert">Check storage size</span>}
      </summary>
      <div>
        <label className="field">
          <span>Toolchain</span>
          <Select
            aria-label="Agent flavor"
            value={flavor}
            onChange={(flavor) => change({ flavor })}
            options={(flavors?.length ? flavors : FALLBACK_AGENT_FLAVORS).map((f) => ({ value: f.name, label: flavorLabel(f) }))}
          />
          <span className="field-hint">
            Your platform admin chooses the available tools. Changing the toolchain later rebuilds the agent.
          </span>
        </label>
        <label className="field">
          <span>Pause after inactivity (seconds)</span>
          <input
            value={idleTimeout}
            onChange={(e) => change({ idleTimeout: e.target.value.replace(/\D/g, "") })}
            inputMode="numeric"
            placeholder="Platform default"
          />
        </label>
        <div className="field agent-form-storage">
          <div className="switch-row">
            <div className="settings-row-text">
              <label htmlFor="agent-form-storage" className="settings-row-title">
                Durable workspace storage
              </label>
              <span className="settings-row-hint">
                Keep the agent&apos;s workspace across restarts. The platform caps the size.
              </span>
            </div>
            <input
              id="agent-form-storage"
              type="checkbox"
              role="switch"
              className="switch-input"
              checked={storageEnabled}
              onChange={(e) => change({ storageEnabled: e.target.checked })}
            />
          </div>
          {storageEnabled ? (
            <div className="storage-size-row">
              <fieldset className="segmented" aria-label="Storage size presets">
                {STORAGE_PRESETS.map((preset) => (
                  <button
                    key={preset}
                    type="button"
                    className={storageSize === preset ? "segmented-btn active" : "segmented-btn"}
                    aria-pressed={storageSize === preset}
                    onClick={() => change({ storageSize: preset })}
                  >
                    {preset}
                  </button>
                ))}
              </fieldset>
              <input
                className="storage-size-input"
                value={storageSize}
                onChange={(e) => change({ storageSize: e.target.value })}
                placeholder="e.g. 3Gi"
                aria-label="Storage size"
              />
              {!isValidStorageSize(storageSize) ? (
                <span className="field-error" role="alert">Must be a positive quantity like 1Gi, 2Gi or 500M.</span>
              ) : null}
            </div>
          ) : null}
        </div>
      </div>
    </details>
  );
}

function ModelNotice({ access, onSetup }: { readonly access: AgentModelAccess; readonly onSetup: () => void }) {
  const guidance = modelGuidance(access);
  if (!guidance) return null;
  if (access.status === "loading") {
    return <div className="agent-model-notice"><Loading>{guidance.title}</Loading></div>;
  }
  const failed = access.status === "error";
  const Icon = failed ? IconRefresh : access.status === "grant" ? IconKey : IconCloud;
  return (
    <div className={failed ? "agent-model-notice error" : "agent-model-notice"}>
      <Icon size={20} />
      <div role={failed ? "alert" : "status"}>
        <strong>{guidance.title}</strong>
        {guidance.hint && <p>{guidance.retry && "You can create this agent now. "}{guidance.hint}</p>}
      </div>
      {guidance.label && (
        <button
          type="button"
          className="btn"
          onClick={guidance.retry ? access.refresh : onSetup}
          disabled={access.checkState === "checking"}
        >
          {access.checkState === "checking" ? <Loading>{guidance.label}</Loading> : guidance.label}
        </button>
      )}
    </div>
  );
}

export function AgentFormModal({
  initial,
  agents = [],
  title,
  squadName,
  submitLabel,
  models = [],
  modelsLoading,
  access,
  startWithModel = false,
  draft,
  flavors,
  onSaveDraft,
  onSubmit,
  onClose,
}: {
  readonly initial?: Partial<Agent>;
  readonly agents?: readonly Agent[];
  readonly title: string;
  readonly squadName?: string;
  readonly submitLabel: string;
  readonly models?: AIModel[];
  readonly modelsLoading?: boolean;
  readonly access?: AgentModelAccess;
  readonly startWithModel?: boolean;
  readonly draft?: AgentDraft;
  readonly flavors?: AgentFlavor[];
  readonly onSaveDraft?: (draft: AgentDraft | undefined) => void;
  readonly onSubmit: (values: AgentFormValues) => Promise<void>;
  readonly onClose: () => void;
}) {
  const [form, setForm] = useState(() => draft ?? agentFormInitials(initial));
  const change = (patch: Partial<AgentDraft>) => setForm((prev) => ({ ...prev, ...patch }));
  const [settingUp, setSettingUp] = useState(startWithModel);
  const [setupBusy, setSetupBusy] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const nameLocked = Boolean(initial?.name);
  const { name, systemPrompt } = form;
  const { result: promptCheck, validating: promptValidating } = usePromptValidation("agent", systemPrompt);
  const promptError = promptErrorMessage(promptCheck);
  const choices = access?.models ?? selectableModels(models);
  const loading = access ? access.status === "loading" : modelsLoading;
  // A restored draft may refer to a model that is no longer granted.
  const aiModelId = nameLocked || findModelById(choices, form.aiModelId) ? form.aiModelId : "";
  const showGuidance = !nameLocked && access && access.status !== "ready";
  const checkingSelection = !nameLocked && !!form.aiModelId && (loading || access?.checkState === "checking");
  const canSaveDraft = onSaveDraft && hasDraftChanges(form);
  const managers = managerChoices(agents);
  const missingManager = !!form.reportsToAgentId && !managers.some((a) => a.id === form.reportsToAgentId);
  const disabled = missingManager || checkingSelection || formSubmitDisabled({ ...form, promptCheck });

  function close() {
    if (busy) return;
    onSaveDraft?.(canSaveDraft ? form : undefined);
    onClose();
  }

  async function submit() {
    if (busy || disabled) return;
    setBusy(true);
    setError("");
    try {
      await onSubmit(buildAgentFormValues({ ...form, aiModelId }));
    } catch (err) {
      setError(submitErrorMessage(err));
      setBusy(false);
    }
  }

  if (settingUp && access) {
    function backToAgent(model?: AIModel) {
      if (model) change({ aiModelId: model.id });
      access?.refresh();
      setSettingUp(false);
    }
    return (
      <Modal title="Model setup" subtitle={squadName} wider panel onClose={() => { if (!setupBusy) backToAgent(); }}>
        <div className="agent-model-setup">
          <AgentModelSetup access={access} onReady={backToAgent} onBusyChange={setSetupBusy} onBack={() => backToAgent()} />
        </div>
      </Modal>
    );
  }

  return (
    <Modal title={title} subtitle={squadName} wider panel onClose={close}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel={submitLabel}
        submitDisabled={disabled}
        cancelLabel={canSaveDraft ? "Save draft" : "Cancel"}
        onCancel={close}
        onSubmit={submit}
      >
        <label className="field">
          <span>Agent name</span>
          <input
            value={name}
            onChange={(e) => change({ name: e.target.value })}
            placeholder="e.g. coder-1"
            readOnly={nameLocked}
            aria-required="true"
          />
          <small className="field-hint">
            {nameLocked ? "An agent’s name cannot change after it is created." : "Choose a unique name across your squads. You can’t rename it later."}
          </small>
        </label>
        {showGuidance && <ModelNotice access={access} onSetup={() => setSettingUp(true)} />}
        {!nameLocked && !showGuidance && (
          <label className="field">
            <span>Primary model <small>(optional)</small> {loading && <Loading compact />}</span>
            <Select
              value={aiModelId}
              disabled={loading}
              onChange={(aiModelId) => change({ aiModelId })}
              options={[
                { value: "", label: loading ? "loading models…" : "Connect later" },
                ...choices.map((m) => ({ value: m.id, label: modelLabel(m) })),
              ]}
            />
            {!aiModelId && !loading && (
              <small className="field-hint">
                {choices.length === 0 && "You have no granted AI models. "}
                You can create this agent now. Connect AI before chatting or assigning tasks.
              </small>
            )}
          </label>
        )}
        {!nameLocked && form.aiModelId && !aiModelId && !checkingSelection && (
          <p className="notice warn" role="status">Your previous model is unavailable. This agent will be created without a model.</p>
        )}
        {nameLocked ? (
          <label className="field">
            <span>Role</span>
            <input value={form.role} onChange={(e) => change({ role: e.target.value })} placeholder="e.g. implementer" />
          </label>
        ) : <AgentRole form={form} change={change} />}
        {(managers.length > 0 || form.reportsToAgentId) && (
          <ReportsToField
            choices={managers}
            value={form.reportsToAgentId}
            onChange={(reportsToAgentId) => change({ reportsToAgentId })}
          />
        )}
        <div className="field agent-instructions">
          <div className="field-label-row agent-instructions-head">
            <label htmlFor="agent-prompt">Instructions <small>(optional)</small></label>
            {!nameLocked && (
              <PromptTemplatePicker
                target="agent"
                currentPrompt={systemPrompt}
                onApply={(systemPrompt) => change({ systemPrompt })}
              />
            )}
          </div>
          <textarea
            id="agent-prompt"
            className="prompt-tall"
            value={systemPrompt}
            onChange={(e) => change({ systemPrompt: e.target.value })}
            placeholder="What should this agent do? Include any rules or examples."
          />
          <small className="field-hint">
            You can use {"{{agent.name}}"} and {"{{squad.name}}"}. Platform, organization and squad rules still apply.
          </small>
          {promptCheck ? (
            <TokenMeter
              tokens={promptCheck.tokens}
              softWarn={promptCheck.soft_warn}
              hardCap={promptCheck.hard_cap}
              levelOverride={promptValidating ? "checking" : null}
            />
          ) : null}
          {promptError ? (
            <div className="notice error" role="alert">
              {promptError}
            </div>
          ) : null}
          {promptCheck?.warnings?.map((w) => (
            <output key={w} className="notice warn" style={{ display: "block" }}>
              {w}
            </output>
          ))}
        </div>
        <AdvancedSettings form={form} change={change} flavors={flavors} />
      </ModalForm>
    </Modal>
  );
}

function submitErrorMessage(err: unknown): string {
  return err instanceof Error ? err.message : "submit failed";
}

function promptErrorMessage(promptCheck: PromptValidateResponse | null): string {
  if (promptCheck && !promptCheck.valid && promptCheck.error) {
    return promptUserMessage({ code: promptCheck.error.code, message: promptCheck.error.message });
  }
  return "";
}

function formSubmitDisabled({
  name,
  storageEnabled,
  storageSize,
  promptCheck,
}: {
  readonly name: string;
  readonly storageEnabled: boolean;
  readonly storageSize: string;
  readonly promptCheck: PromptValidateResponse | null;
}): boolean {
  if (name.trim() === "") {
    return true;
  }
  if (storageEnabled && !isValidStorageSize(storageSize)) {
    return true;
  }
  return saveBlockedByValidation(promptCheck);
}

function buildAgentFormValues({
  name,
  role,
  reportsToAgentId,
  systemPrompt,
  idleTimeout,
  storageEnabled,
  storageSize,
  aiModelId,
  flavor,
}: AgentDraft): AgentFormValues {
  return {
    name: name.trim(),
    role: role.trim(),
    ...(reportsToAgentId ? { reports_to_agent_id: reportsToAgentId } : {}),
    system_prompt: systemPrompt,
    idle_timeout_sec: idleTimeout.trim() === "" ? 0 : Number(idleTimeout),
    storage_enabled: storageEnabled,
    storage_size: storageEnabled ? storageSize.trim() : "",
    ...(aiModelId ? { ai_model_id: aiModelId } : {}),
    flavor,
  };
}
