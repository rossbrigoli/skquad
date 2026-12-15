"use client";

import { useState } from "react";
import { Modal, ModalForm } from "./Modal";
import { TokenMeter } from "./TokenMeter";
import { PromptTemplatePicker } from "./PromptTemplatePicker";
import { usePromptValidation } from "../lib/usePromptValidation";
import { promptUserMessage, saveBlockedByValidation, type PromptValidateResponse } from "../lib/prompt";
import type { Agent } from "../lib/api";
import type { AIModel } from "../lib/aimodels";
import { modelLabel } from "../lib/agentLlm";
import {
  FALLBACK_AGENT_FLAVORS,
  agentFlavorOf,
  flavorLabel,
  type AgentFlavor,
} from "../lib/agentFlavors";
import {
  DEFAULT_AGENT_STORAGE_SIZE,
  STORAGE_PRESETS,
  isValidStorageSize,
} from "../lib/agentStorage";
import { Select } from "./Select";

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
  system_prompt: string;
  idle_timeout_sec: number;
  storage_enabled: boolean;
  storage_size: string;
  ai_model_id: string;
  // S-294: toolchain flavor name; "base" = the platform default image.
  flavor: string;
};

// agentFormInitials derives the initial field values (extracted to keep
// AgentFormModal under the cognitive-complexity limit; behaviour identical).
function agentFormInitials(initial?: Partial<Agent>) {
  return {
    name: initial?.name ?? "",
    aiModelId: initial?.ai_model_id ?? "",
    // S-294: flavor picker — name only; the server resolves the image.
    flavor: agentFlavorOf(initial),
    role: initial?.role ?? "",
    systemPrompt: initial?.system_prompt ?? "",
    // S-183: empty = follow the platform idle scale-to-zero setting (0).
    idleTimeout: initial?.idle_timeout_sec ? String(initial.idle_timeout_sec) : "",
    storageEnabled: initial?.storage_enabled ?? false,
    storageSize: initialStorageSize(initial),
  };
}

export function AgentFormModal({
  initial,
  title,
  submitLabel,
  models,
  modelsLoading,
  flavors,
  onSubmit,
  onClose,
}: {
  readonly initial?: Partial<Agent>;
  readonly title: string;
  readonly submitLabel: string;
  readonly models?: AIModel[];
  readonly modelsLoading?: boolean;
  readonly flavors?: AgentFlavor[];
  readonly onSubmit: (values: AgentFormValues) => Promise<void>;
  readonly onClose: () => void;
}) {
  const init = agentFormInitials(initial);
  const [name, setName] = useState(init.name);
  const [aiModelId, setAiModelId] = useState(init.aiModelId);
  const [flavor, setFlavor] = useState(init.flavor);
  // S-156: names are immutable after creation (K8s namespace/deployment
  // names are derived from them). Edit mode renders the name read-only.
  const nameLocked = Boolean(initial?.name);
  const [role, setRole] = useState(init.role);
  const [systemPrompt, setSystemPrompt] = useState(init.systemPrompt);
  const [idleTimeout, setIdleTimeout] = useState(init.idleTimeout);
  const [storageEnabled, setStorageEnabled] = useState(init.storageEnabled);
  const [storageSize, setStorageSize] = useState(init.storageSize);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // S-PROMPT WP4: layer-4 validation battery runs debounced while typing;
  // reserved tokens / unknown template vars / hard-cap over are surfaced
  // inline and block submit before the PATCH ever fires.
  const { result: promptCheck, validating: promptValidating } = usePromptValidation("agent", systemPrompt);
  const promptError = promptErrorMessage(promptCheck);

  return (
    <Modal title={title} wider onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel={submitLabel}
        submitDisabled={formSubmitDisabled({ name, aiModelId, editing: Boolean(initial?.name), storageEnabled, storageSize, promptCheck })}
        onCancel={onClose}
        onSubmit={async () => {
          if (storageEnabled && !isValidStorageSize(storageSize)) {
            setError("Enter a valid storage size, e.g. 1Gi, 2Gi or 500M.");
            return;
          }
          setBusy(true);
          setError("");
          try {
            await onSubmit(buildAgentFormValues({ name, role, systemPrompt, idleTimeout, storageEnabled, storageSize, aiModelId, flavor }));
          } catch (err) {
            setError(submitErrorMessage(err));
            setBusy(false);
          }
        }}
      >
        <label className="field">
          <span>Name</span>
          <input
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder="e.g. coder-1"
            autoFocus={!nameLocked}
            readOnly={nameLocked}
          />
          {nameLocked && <small className="field-hint">An agent&apos;s name cannot change after it is created.</small>}
        </label>
        <div className="field-row">
          <label className="field">
            <span>Role</span>
            <input value={role} onChange={(e) => setRole(e.target.value)} placeholder="e.g. implementer" />
          </label>
          <label className="field">
            <span>Idle timeout (seconds)</span>
            <input
              value={idleTimeout}
              onChange={(e) => setIdleTimeout(e.target.value.replace(/\D/g, ""))}
              inputMode="numeric"
              placeholder="Platform default"
            />
          </label>
        </div>
        {/* S-294: selectable toolchain flavor. The dropdown lists the
            flavors this deployment allows (chart agentFlavors); "base"
            is the platform default agent image. */}
        <label className="field">
          <span>Flavor (toolchain)</span>
          <Select
            aria-label="Agent flavor"
            value={flavor}
            onChange={setFlavor}
            options={(flavors?.length ? flavors : FALLBACK_AGENT_FLAVORS).map((f) => ({ value: f.name, label: flavorLabel(f) }))}
          />
          <span className="field-hint">
            The tools installed where the agent works. Changing it later rebuilds the agent; your
            platform admin decides which flavors are offered.
          </span>
        </label>
        {/* S-476: the template picker sits on the prompt's label row
            instead of floating above it. */}
        <div className="field">
          <div className="field-label-row">
            <label htmlFor="agent-form-prompt">Agent prompt</label>
            {!initial?.name ? (
              <PromptTemplatePicker
                target="agent"
                currentPrompt={systemPrompt}
                onApply={(content) => setSystemPrompt(content)}
              />
            ) : null}
          </div>
          <textarea
            id="agent-form-prompt"
            className="prompt-tall"
            value={systemPrompt}
            onChange={(e) => setSystemPrompt(e.target.value)}
            placeholder="Who this agent is and how it works"
          />
          <span className="field-hint">
            The agent&apos;s identity and way of working. It cannot relax the platform, organization
            or squad prompts. Variables like {"{{agent.name}}"} and {"{{squad.name}}"} are filled in;
            &lt;skquad_…&gt; tags are not allowed.
          </span>
        </div>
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
        {!initial?.name ? (
          <label className="field">
            <span>Primary model</span>
            <Select
              value={aiModelId}
              onChange={setAiModelId}
              options={[
                { value: "", label: modelsLoading ? "loading models…" : "— pick a model —" },
                ...(models ?? []).map((m) => ({ value: m.id, label: modelLabel(m) })),
              ]}
            />
            <span className="field-hint">
              Required. The agent&apos;s access to the model is set up when it is created. You can
              change the model or add a fallback later on the agent&apos;s Configuration tab.
            </span>
            {(models ?? []).length === 0 && !modelsLoading ? (
              <span className="field-error" role="alert">
                You have no granted AI models. Ask a platform admin to grant you one in Settings →
                Users before creating an agent.
              </span>
            ) : null}
          </label>
        ) : null}
        {/* S-476: durable storage is a switch row like the agent page's
            Configuration tab; the size presets appear when it is on. */}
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
              onChange={(e) => setStorageEnabled(e.target.checked)}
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
                    onClick={() => setStorageSize(preset)}
                  >
                    {preset}
                  </button>
                ))}
              </fieldset>
              <input
                className="storage-size-input"
                value={storageSize}
                onChange={(e) => setStorageSize(e.target.value)}
                placeholder="e.g. 3Gi"
                aria-label="Storage size"
              />
              {!isValidStorageSize(storageSize) ? (
                <span className="field-error">Must be a positive quantity like 1Gi, 2Gi or 500M.</span>
              ) : null}
            </div>
          ) : null}
        </div>
      </ModalForm>
    </Modal>
  );
}

// S-189/S3776: helpers extracted from AgentFormModal (pure logic, unit
// behaviour unchanged).

// S-189/S3776: small pure helpers extracted from the modal body to keep
// its cognitive complexity under the limit.
function initialStorageSize(initial?: Partial<Agent>): string {
  return initial?.storage_size ? initial.storage_size : DEFAULT_AGENT_STORAGE_SIZE;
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
  aiModelId,
  editing,
  storageEnabled,
  storageSize,
  promptCheck,
}: {
  readonly name: string;
  readonly aiModelId: string;
  readonly editing: boolean;
  readonly storageEnabled: boolean;
  readonly storageSize: string;
  readonly promptCheck: PromptValidateResponse | null;
}): boolean {
  if (name.trim() === "") {
    return true;
  }
  if (aiModelId === "" && !editing) {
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
  systemPrompt,
  idleTimeout,
  storageEnabled,
  storageSize,
  aiModelId,
  flavor,
}: {
  readonly name: string;
  readonly role: string;
  readonly systemPrompt: string;
  readonly idleTimeout: string;
  readonly storageEnabled: boolean;
  readonly storageSize: string;
  readonly aiModelId: string;
  readonly flavor: string;
}): AgentFormValues {
  return {
    name: name.trim(),
    role: role.trim(),
    system_prompt: systemPrompt,
    idle_timeout_sec: idleTimeout.trim() === "" ? 0 : Number(idleTimeout),
    storage_enabled: storageEnabled,
    storage_size: storageEnabled ? storageSize.trim() : "",
    ai_model_id: aiModelId,
    flavor,
  };
}
