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
          {nameLocked && (
            <small className="field-hint">
              Agent names cannot be renamed after creation — the Kubernetes deployment name is derived from it.
            </small>
          )}
        </label>
        <div className="field-row">
          <label className="field">
            <span>Role</span>
            <input value={role} onChange={(e) => setRole(e.target.value)} placeholder="e.g. implementer" />
          </label>
          <label className="field">
            <span>Idle timeout (sec)</span>
            <input
              value={idleTimeout}
              onChange={(e) => setIdleTimeout(e.target.value.replace(/\D/g, ""))}
              inputMode="numeric"
              placeholder="Platform default (15 min)"
            />
          </label>
        </div>
        {/* S-294: selectable toolchain flavor. The dropdown lists the
            flavors this deployment allows (chart agentFlavors); "base"
            is the platform default agent image. */}
        <label className="field">
          <span>Flavor (toolchain)</span>
          <select aria-label="Agent flavor" value={flavor} onChange={(e) => setFlavor(e.target.value)}>
            {(flavors?.length ? flavors : FALLBACK_AGENT_FLAVORS).map((f) => (
              <option key={f.name} value={f.name}>
                {flavorLabel(f)}
              </option>
            ))}
          </select>
          <span className="field-hint">
            Container toolchain profile for the agent pod. Changing it later rebuilds the agent
            with the new image; available flavors are managed by your platform admin.
          </span>
        </label>
        {!initial?.name ? (
          <PromptTemplatePicker
            target="agent"
            currentPrompt={systemPrompt}
            onApply={(content) => setSystemPrompt(content)}
          />
        ) : null}
        <label className="field">
          <span>Agent prompt (layer 4 — your agent&rsquo;s identity and personality)</span>
          <textarea
            className="prompt-tall"
            value={systemPrompt}
            onChange={(e) => setSystemPrompt(e.target.value)}
            placeholder="Persona and operating instructions for this agent"
          />
          <span className="field-hint">
            Cannot relax the platform, organization, or squad layers above it. Template variables
            like {"{{agent.name}}"} or {"{{squad.name}}"} are substituted at compose time; reserved
            &lt;skquad_…&gt; delimiters are rejected.
          </span>
        </label>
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
            <select value={aiModelId} onChange={(e) => setAiModelId(e.target.value)}>
              <option value="">
                {modelsLoading ? "loading models…" : "— pick a model —"}
              </option>
              {(models ?? []).map((m) => (
                <option key={m.id} value={m.id}>
                  {modelLabel(m)}
                </option>
              ))}
            </select>
            <span className="field-hint">
              Required. The agent&apos;s runtime identity (credentials + gateway key) is
              provisioned automatically at creation with this model. You can rebind the model
              or add a fallback later on the agent&apos;s Configuration tab.
            </span>
            {(models ?? []).length === 0 && !modelsLoading ? (
              <p className="field-hint" style={{ color: "var(--danger, #c0392b)" }}>
                You have no granted AI models — ask a platform admin to grant you one in
                Settings → Access before creating an agent.
              </p>
            ) : null}
          </label>
        ) : null}
        <div className="field">
          <label className="field-checkbox">
            <input
              type="checkbox"
              checked={storageEnabled}
              onChange={(e) => setStorageEnabled(e.target.checked)}
            />
            <span>Durable workspace storage</span>
          </label>
          {storageEnabled ? (
            <>
              <div style={{ display: "flex", gap: "0.4rem", marginTop: "0.5rem", flexWrap: "wrap" }}>
                {STORAGE_PRESETS.map((preset) => (
                  <button
                    key={preset}
                    type="button"
                    className={`btn btn-sm${storageSize === preset ? " btn-primary" : ""}`}
                    onClick={() => setStorageSize(preset)}
                  >
                    {preset}
                  </button>
                ))}
              </div>
              <input
                value={storageSize}
                onChange={(e) => setStorageSize(e.target.value)}
                placeholder="custom, e.g. 3Gi"
                style={{ marginTop: "0.5rem" }}
                aria-label="Storage size"
              />
              {!isValidStorageSize(storageSize) ? (
                <p className="field-hint" style={{ color: "var(--danger, #c0392b)" }}>
                  Must be a positive quantity like 1Gi, 2Gi or 500M.
                </p>
              ) : null}
            </>
          ) : null}
          <p className="field-hint">
            Durable workspace storage that survives restarts. The platform caps the maximum size;
            the storage class is managed by your platform admin.
          </p>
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
