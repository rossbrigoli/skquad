"use client";

import { useEffect, useState, type ReactNode } from "react";
import { Loading } from "./Loading";
import { Modal, ModalForm } from "./Modal";
import { Select } from "./Select";
import { SettingsDisclosure } from "./SettingsDisclosure";
import { useAuth } from "../lib/auth";
import { apiGet, apiPatch, apiPost, type AIProvider } from "../lib/api";
import {
  buildAIModelPayload,
  emptyAIModelForm,
  formFromAIModel,
  formatProviderGatewaySync,
  formatMetadataResult,
  applyProviderMetadata,
  isDuplicateModel,
  modelFieldMode,
  parseProviderModels,
  parseProviderModelMetadata,
  PRICING_RATE_KEYS,
  PRICING_RATE_LABELS,
  MAX_CONTEXT_WINDOW,
  type AIModelFormValues,
  type AIModel,
} from "../lib/aimodels";
import { kindOptionsFor } from "../lib/providerKinds";
import { formatMaskedApiKey } from "../lib/providerKey";
import {
  buildModelTestPayload,
  buildProviderTestPayload,
  failureResult,
  formatTestResult,
  parseTestResult,
  testResultClass,
  TEST_TIMEOUT_MS,
  type TestResult,
} from "../lib/providerTest";
import { asThinkingLevel, thinkingLevelLabel } from "../lib/thinking";

// S-180: shared one-line status shown next to the pre-save Test buttons.
type TestState = "idle" | "testing" | "done";

function TestStatus({ state, result }: { readonly state: TestState; readonly result: TestResult | null }) {
  if (state === "done" && result) {
    return (
      <output className={testResultClass(result)}>
        {result.ok ? "✓ " : "✗ "}
        {formatTestResult(result)}
      </output>
    );
  }
  return null;
}

function errorMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

function duplicateModelMessage(err: unknown): string {
  const detail = err instanceof Error ? err.message : "";
  return `Duplicate model: ${detail}`;
}

function RegistrationFrame({
  inline,
  title,
  onClose,
  children,
}: {
  readonly inline: boolean;
  readonly title: string;
  readonly onClose: () => void;
  readonly children: ReactNode;
}) {
  if (inline) return <>{children}</>;
  return <Modal title={title} onClose={onClose}>{children}</Modal>;
}

export function AIModelModal({
  model,
  providers,
  onClose,
  onSaved,
  onBusyChange,
  inline = false,
  initialProviderId = "",
}: {
  readonly model: AIModel | null;
  readonly providers: AIProvider[];
  readonly onClose: () => void;
  readonly onSaved: (saved: AIModel) => void;
  readonly onBusyChange?: (busy: boolean) => void;
  readonly inline?: boolean;
  readonly initialProviderId?: string;
}) {
  const { token } = useAuth();
  const [values, setValues] = useState<AIModelFormValues>(() =>
    model ? formFromAIModel(model) : { ...emptyAIModelForm(), provider_id: initialProviderId }
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // S-125: live model list from the selected provider's model endpoint.
  const [providerModels, setProviderModels] = useState<string[]>([]);
  const [modelsLoading, setModelsLoading] = useState(false);
  const [modelsError, setModelsError] = useState("");
  // S-180: pre-save model round-trip test — "Reply exactly with PONG"
  // against the provider's stored credential. Works before the model is
  // registered; nothing is persisted by the test.
  const [testState, setTestState] = useState<TestState>("idle");
  const [testResult, setTestResult] = useState<TestResult | null>(null);
  // S-208: "Fetch from provider" metadata prefill (context window +
  // pricing). Empty fields only — never overwrites admin edits; missing
  // values surface as a "not available from provider" hint.
  const [metaState, setMetaState] = useState<"idle" | "loading" | "done">("idle");
  const [metaMessage, setMetaMessage] = useState("");

  function resetTest() {
    setTestState("idle");
    setTestResult(null);
    setMetaState("idle");
    setMetaMessage("");
  }

  async function fetchProviderMetadata() {
    const providerId = values.provider_id;
    const modelName = values.model_name.trim();
    if (providerId === "" || modelName === "") return;
    setMetaState("loading");
    setMetaMessage("");
    try {
      const body = await apiGet<unknown>(
        `/registry/ai-providers/${providerId}/model-metadata?model=${encodeURIComponent(modelName)}`,
        token,
      );
      const meta = parseProviderModelMetadata(body);
      let message = "";
      setValues((v) => {
        const result = applyProviderMetadata(v, meta);
        message = formatMetadataResult(result);
        return result.values;
      });
      setMetaMessage(message);
    } catch (err) {
      setMetaMessage(`Fetch failed: ${errorMessage(err, "provider metadata fetch failed")}`);
    } finally {
      setMetaState("done");
    }
  }

  async function runModelTest() {
    setTestState("testing");
    setTestResult(null);
    try {
      const payload = buildModelTestPayload(values.provider_id, values.model_name);
      const raw = await apiPost<unknown>("/ai-models/test", token, payload, { timeoutMs: TEST_TIMEOUT_MS });
      setTestResult(parseTestResult(raw));
    } catch (err) {
      setTestResult(failureResult(err, "model test request failed"));
    } finally {
      setTestState("done");
    }
  }

  // Re-query whenever the provider changes. The providerId guard drops
  // stale responses (fast provider switches must not clobber the new
  // provider's list). Clearing the provider resets the model name so a
  // name from another provider can't be submitted by accident.
  useEffect(() => {
    const providerId = values.provider_id;
    if (providerId === "") {
      // eslint-disable-next-line react-hooks/set-state-in-effect -- reset-on-clear for the provider model list
      setProviderModels([]);
      setModelsError("");
      setModelsLoading(false);
      return;
    }
    let active = true;
    setModelsLoading(true);
    setModelsError("");
    setProviderModels([]);
    const loadProviderModels = async () => {
      try {
        const body = await apiGet<unknown>(`/registry/ai-providers/${providerId}/models`, token);
        if (!active) return;
        setProviderModels(parseProviderModels(body));
      } catch (err) {
        if (!active) return;
        setModelsError(err instanceof Error ? err.message : "model list fetch failed");
      } finally {
        if (active) setModelsLoading(false);
      }
    };
    // Fire-and-forget: the effect cannot await; staleness is guarded by `active`.
    loadProviderModels();
    return () => {
      active = false;
    };
  }, [values.provider_id, token]);

  // (Model name is cleared explicitly in the provider select's onChange —
  // never implicitly on list load, so an existing edit's value survives.)

  function setField<K extends keyof AIModelFormValues>(key: K, value: AIModelFormValues[K]) {
    setValues((v) => ({ ...v, [key]: value }));
  }

  // 0082: draft text for the thinking-levels list editor ("add" input).
  const [newThinkingLevel, setNewThinkingLevel] = useState("");

  function addThinkingLevel() {
    const level = asThinkingLevel(newThinkingLevel);
    if (!level) return;
    setValues((v) =>
      v.thinking_levels.includes(level)
        ? v
        : {
            ...v,
            thinking_levels: [...v.thinking_levels, level].slice(0, 8),
            // First entry added becomes the default unless one is set.
            default_thinking_level: v.default_thinking_level || level,
          },
    );
    setNewThinkingLevel("");
  }

  function removeThinkingLevel(level: string) {
    setValues((v) => {
      const next = v.thinking_levels.filter((l) => l !== level);
      return {
        ...v,
        thinking_levels: next,
        default_thinking_level:
          v.default_thinking_level === level ? (next[0] ?? "") : v.default_thinking_level,
      };
    });
  }

  function setRate(key: (typeof PRICING_RATE_KEYS)[number], raw: string) {
    setValues((v) => ({ ...v, pricing: { ...v.pricing, [key]: raw } }));
  }

  const mode = modelFieldMode(values.provider_id !== "", modelsLoading, modelsError);
  const modelListId = `provider-models-${values.provider_id || "none"}`;

  function modelNameControl() {
    if (mode === "none") {
      return <input value="" disabled placeholder="Select a provider first…" />;
    }
    if (mode === "loading") {
      return <Loading>Loading models from provider…</Loading>;
    }
    if (mode === "fallback") {
      return (
        <>
          <input
            value={values.model_name}
            onChange={(e) => {
              setField("model_name", e.target.value);
              resetTest();
            }}
            placeholder="gpt-6-sol"
            autoFocus
          />
          <span className="field-hint">
            Couldn&rsquo;t load the provider&rsquo;s model list ({modelsError}) — type the model name manually.
          </span>
        </>
      );
    }
    return (
      <>
        <input
          value={values.model_name}
          onChange={(e) => {
            setField("model_name", e.target.value);
            resetTest();
          }}
          placeholder="Select a model, or type to filter…"
          autoFocus
          list={modelListId}
        />
        <datalist id={modelListId}>
          {providerModels.map((m) => (
            <option key={m} value={m} />
          ))}
        </datalist>
      </>
    );
  }

  // S-438/0082: thinking capability is declared here because providers
  // expose no capability API. An empty list omits reasoning_effort.
  const thinkingLevels = (
    <fieldset className="field thinking-levels-field">
      <legend>Thinking levels (reasoning effort)</legend>
      {values.thinking_levels.length > 0 ? (
        <ul className="thinking-level-list">
          {values.thinking_levels.map((level) => (
            <li key={level} className="thinking-level-item">
              <label className="thinking-level-default">
                <input
                  type="radio"
                  name="model-default-thinking-level"
                  aria-label={`Default thinking level ${level}`}
                  checked={values.default_thinking_level === level}
                  onChange={() => setField("default_thinking_level", level)}
                />
                <span>{thinkingLevelLabel(level)}</span>
              </label>
              {values.default_thinking_level === level ? <span className="tag">Default</span> : null}
              <button
                type="button"
                className="btn btn-sm btn-ghost"
                aria-label={`Remove ${level} thinking level`}
                onClick={() => removeThinkingLevel(level)}
              >
                Remove
              </button>
            </li>
          ))}
        </ul>
      ) : (
        <span className="field-hint">
          No thinking levels — reasoning_effort is never sent to this model.
        </span>
      )}
      <div className="thinking-level-add">
        <input
          type="text"
          value={newThinkingLevel}
          placeholder="e.g. xhigh"
          aria-label="New thinking level"
          onChange={(e) => setNewThinkingLevel(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter") {
              e.preventDefault();
              addThinkingLevel();
            }
          }}
        />
        <button
          type="button"
          className="btn btn-sm"
          onClick={addThinkingLevel}
          disabled={!asThinkingLevel(newThinkingLevel)}
        >
          Add
        </button>
      </div>
      <span className="field-hint">
        List the effort values this model accepts, in order (lowercase, max 8). Pick the
        radio of the level to use by default.
      </span>
    </fieldset>
  );

  return (
    <RegistrationFrame inline={inline} title={model ? `Edit “${model.display_name || model.model_name}”` : "Register AI model"} onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel={model ? "Save changes" : inline ? "Register model" : "Register"}
        cancelLabel={inline ? "Back to agent" : undefined}
        submitDisabled={values.provider_id === "" || values.model_name.trim() === ""}
        onCancel={onClose}
        testArea={
          <>
            {/* S-180 follow-up: Test moved into the footer button row so
                it matches Cancel/Save instead of floating mid-form. */}
            <button
              type="button"
              className="btn"
              disabled={
                testState === "testing" || values.provider_id === "" || values.model_name.trim() === ""
              }
              onClick={() => {
                runModelTest();
              }}
            >
              {testState === "testing" ? <Loading>Testing…</Loading> : "Test model"}
            </button>
            <TestStatus state={testState} result={testResult} />
          </>
        }
        onSubmit={async () => {
          setBusy(true);
          onBusyChange?.(true);
          setError("");
          try {
            const body = buildAIModelPayload(values);
            const saved = model
              ? await apiPatch<AIModel>(`/ai-models/${model.id}`, token, body)
              : await apiPost<AIModel>("/ai-models", token, body);
            onSaved(saved);
          } catch (err) {
            // Field-named validation errors from the API (and the local
            // payload builder) surface verbatim — e.g.
            // "cached_input_per_1m in pricing must be numeric".
            const dup = isDuplicateModel(err);
            setError(dup ? duplicateModelMessage(err) : errorMessage(err, "save failed"));
            setBusy(false);
          } finally {
            onBusyChange?.(false);
          }
        }}
      >
        <div className="field-row">
          <label className="field">
            <span>{inline ? "Provider" : "Provider (credential holder)"}</span>
            <Select
              value={values.provider_id}
              placeholder="Select provider…"
              onChange={(v) => {
                setField("provider_id", v);
                setField("model_name", "");
                resetTest();
              }}
              options={providers.map((p) => ({ value: p.id, label: p.name }))}
            />
          </label>
          <div className="field">
            <span>Model name</span>
            {modelNameControl()}
          </div>
        </div>
        <div className="field-row">
          <label className="field">
            <span>Display name (optional — defaults to model name)</span>
            <input
              value={values.display_name}
              onChange={(e) => setField("display_name", e.target.value)}
              placeholder="GPT-6 Sol"
            />
          </label>
          <div className="field">
            <span>Context window (tokens)</span>
            <input
              type="number"
              min={0}
              max={MAX_CONTEXT_WINDOW}
              value={values.context_window}
              onChange={(e) => setField("context_window", e.target.value)}
              placeholder="200000"
            />
            {/* S-208: prefill context window + pricing from the provider's
                model metadata. Empty fields only; never fabricated. */}
            <span style={{ display: "flex", alignItems: "center", gap: 8, marginTop: 4 }}>
              <button
                type="button"
                className="btn btn-sm"
                disabled={
                  metaState === "loading" || values.provider_id === "" || values.model_name.trim() === ""
                }
                onClick={() => {
                  void fetchProviderMetadata();
                }}
              >
                {metaState === "loading" ? <Loading>Fetching…</Loading> : "Fetch from provider"}
              </button>
              {metaState === "done" && metaMessage !== "" ? (
                <span className="field-hint">{metaMessage}</span>
              ) : null}
            </span>
          </div>
        </div>
        {/* S-208: checkbox rows use .field-checkbox so the full-width
            .field input treatment no longer stretches the boxes. */}
        <label className="field field-checkbox">
          <input
            type="checkbox"
            checked={values.supports_tools}
            onChange={(e) => setField("supports_tools", e.target.checked)}
          />
          <span>Supports tool calling</span>
        </label>
        <label className="field field-checkbox">
          <input
            type="checkbox"
            checked={values.supports_vision}
            onChange={(e) => setField("supports_vision", e.target.checked)}
          />
          <span>Supports vision (image input)</span>
        </label>
        {inline ? (
          <SettingsDisclosure id="agent-model-thinking" title="Thinking levels (optional)">
            {thinkingLevels}
          </SettingsDisclosure>
        ) : thinkingLevels}
        {inline && <p className="modal-intro">All four prices are required. Enter 0 for any rate your provider does not charge.</p>}
        <div className="field-row">
          {PRICING_RATE_KEYS.map((key) => (
            <label key={key} className="field">
              <span>{PRICING_RATE_LABELS[key]} ($ per 1M tokens)</span>
              <input
                type="number"
                min={0}
                step="any"
                value={values.pricing[key]}
                onChange={(e) => setRate(key, e.target.value)}
                placeholder="0.00"
              />
            </label>
          ))}
        </div>
        <label className="field">
          <span>Long-context threshold (tokens, optional)</span>
          <input
            type="number"
            min={0}
            value={values.long_context_threshold_tokens}
            onChange={(e) => setField("long_context_threshold_tokens", e.target.value)}
            placeholder="272000"
          />
          <span className="field-hint">
            {inline
              ? "Leave blank if your provider charges a single rate for all context sizes."
              : "Top-level field: splits short vs long context pricing tiers (ADR-0010 D8). All four rates are required."}
          </span>
        </label>
      </ModalForm>
    </RegistrationFrame>
  );
}

export function ProviderModal({
  provider,
  onClose,
  onSaved,
  onBusyChange,
  inline = false,
}: {
  readonly provider: AIProvider | null;
  readonly onClose: () => void;
  // note: the gateway outcome of an edit (S-430), shown after the save.
  readonly onSaved: (note?: string, created?: AIProvider) => void;
  readonly onBusyChange?: (busy: boolean) => void;
  readonly inline?: boolean;
}) {
  const { token } = useAuth();
  const [name, setName] = useState(provider?.name ?? "");
  const [kind, setKind] = useState(provider?.kind ?? "openai");
  const [baseUrl, setBaseUrl] = useState(provider?.base_url ?? "");
  // S-155: paste the key directly; the control-plane stores it as a
  // Kubernetes Secret. On edit, the current key shows masked and an
  // empty input means "keep unchanged".
  const [apiKey, setApiKey] = useState("");
  // WP8 (0014): default_model / models inputs removed from the provider
  // form — model configuration lives on the AI Models underneath.
  // S-128: no provider-level pricing — rates belong on the AI Models.
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // S-180: pre-save connection test — runs against the CURRENT form
  // values (base URL + pasted key); on edit, a blank key falls back to
  // the stored Secret server-side. Nothing is persisted by the test.
  const [testState, setTestState] = useState<TestState>("idle");
  const [testResult, setTestResult] = useState<TestResult | null>(null);

  function resetTest() {
    setTestState("idle");
    setTestResult(null);
  }

  async function runTest() {
    setTestState("testing");
    setTestResult(null);
    try {
      const payload = buildProviderTestPayload({ base_url: baseUrl, api_key: apiKey, providerId: provider?.id, kind });
      const raw = await apiPost<unknown>("/registry/ai-providers/test", token, payload, { timeoutMs: TEST_TIMEOUT_MS });
      setTestResult(parseTestResult(raw));
    } catch (err) {
      setTestResult(failureResult(err, "test request failed"));
    } finally {
      setTestState("done");
    }
  }

  let keyPlaceholder = "Paste API key (stored as a Kubernetes Secret)";
  let keyHint = "Stored as a Kubernetes Secret by the platform — no manual kubectl needed.";
  if (provider?.has_api_key) {
    keyPlaceholder = formatMaskedApiKey(provider.api_key_masked);
    keyHint = "Stored as a Kubernetes Secret by the platform. Leave blank to keep the current key.";
  } else if (inline) {
    keyPlaceholder = "Paste your provider API key";
    keyHint = "Use a provider key, separate from your Skquad login. Leave blank for a keyless server.";
  }

  return (
    <RegistrationFrame inline={inline} title={provider ? `Edit provider “${provider.name}”` : "Register AI provider"} onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel={provider ? "Save changes" : inline ? "Register provider" : "Register"}
        cancelLabel={inline ? "Back to agent" : undefined}
        submitDisabled={name.trim() === "" || baseUrl.trim() === "" || kind.trim() === ""}
        onCancel={onClose}
        testArea={
          <>
            {/* S-180 follow-up: Test moved into the footer button row so
                it matches Cancel/Save instead of floating mid-form. */}
            <button
              type="button"
              className="btn"
              disabled={testState === "testing" || (baseUrl.trim() === "" && !provider)}
              onClick={() => {
                runTest();
              }}
            >
              {testState === "testing" ? <Loading>Testing…</Loading> : "Test connection"}
            </button>
            <TestStatus state={testState} result={testResult} />
          </>
        }
        onSubmit={async () => {
          setBusy(true);
          onBusyChange?.(true);
          setError("");
          try {
            const body: Record<string, string> = {
              name: name.trim(),
              kind: kind.trim(),
              base_url: baseUrl.trim(),
            };
            // Only send a key when one was typed; omitting keeps the
            // stored Secret (S-155).
            if (apiKey.trim() !== "") {
              body.api_key = apiKey.trim();
            }
            if (provider) {
              const saved = await apiPatch<unknown>(`/registry/ai-providers/${provider.id}`, token, body);
              onSaved(formatProviderGatewaySync(saved));
            } else {
              const created = await apiPost<AIProvider>("/registry/ai-providers", token, body);
              onSaved(undefined, created);
            }
          } catch (err) {
            setError(err instanceof Error ? err.message : "save failed");
            setBusy(false);
          } finally {
            onBusyChange?.(false);
          }
        }}
      >
        <div className="field-row">
          <label className="field">
            <span>{inline ? "Provider name" : "Name"}</span>
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder="openai-prod" autoFocus />
          </label>
          <label className="field">
            <span>{inline ? "API type" : "Kind"}</span>
            {/* S-132: dropdown of known API kinds instead of free text. */}
            <Select
              value={kind}
              onChange={(next) => {
                setKind(next);
                resetTest();
              }}
              options={kindOptionsFor(provider?.kind)}
            />
          </label>
        </div>
        <label className="field">
          <span>Base URL</span>
          <input
            value={baseUrl}
            onChange={(e) => {
              setBaseUrl(e.target.value);
              resetTest();
            }}
            placeholder="https://api.openai.com/v1"
          />
        </label>
        {/* S-180 follow-up: full-width API key field (was stuck in a
            two-column field-row, so it only took half the dialog). */}
        <label className="field">
          <span>API key</span>
          {/* S-155: paste-to-secret. type=password so the pasted key
              never renders in cleartext. S-187: the placeholder is just
              the masked key (fixed mask + last 5 chars from
              api_key_masked); the "keep current" semantics moved to the
              helper text below. */}
          <input
            type="password"
            value={apiKey}
            onChange={(e) => {
              setApiKey(e.target.value);
              resetTest();
            }}
            autoComplete="new-password"
            placeholder={keyPlaceholder}
          />
          <small className="field-hint">{keyHint}</small>
        </label>
      </ModalForm>
    </RegistrationFrame>
  );
}
