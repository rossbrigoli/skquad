"use client";

import { useEffect, useMemo, useState } from "react";
import { AuthGate } from "../../components/AuthGate";
import { AppShell } from "../../components/AppShell";
import { SettingsTabs, settingsTabFromQuery, type SettingsTab } from "../../components/SettingsTabs";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { EmptyState } from "../../components/EmptyState";
import { Modal, ModalForm } from "../../components/Modal";
import { useAuth } from "../../lib/auth";
import { useApi } from "../../lib/useApi";
import {
  apiDelete,
  apiGet,
  apiPatch,
  apiPost,
  apiPut,
  ApiError,
  type AIProvider,
} from "../../lib/api";
import {
  buildAIModelPayload,
  emptyAIModelForm,
  formFromAIModel,
  formatCascadeReport,
  formatProviderGatewaySync,
  formatInUseMessage,
  formatMetadataResult,
  applyProviderMetadata,
  grantedModelIds,
  grantDiff,
  groupModelsByProvider,
  inUseConflict,
  isDuplicateModel,
  isPlatformAdmin,
  modelFieldMode,
  PLATFORM_ADMIN_ROLE,
  parseProviderModels,
  parseProviderModelMetadata,
  PRICING_RATE_KEYS,
  PRICING_RATE_LABELS,
  withForce,
  MAX_CONTEXT_WINDOW,
  type AIModel,
  type AIModelFormValues,
  type AdminUser,
  type CascadeReport,
  type ModelUsageEntry,
} from "../../lib/aimodels";
import { kindOptionsFor } from "../../lib/providerKinds";
import { formatMaskedApiKey } from "../../lib/providerKey";
import {
  buildModelTestPayload,
  buildProviderTestPayload,
  failureResult,
  formatTestResult,
  parseTestResult,
  testResultClass,
  TEST_TIMEOUT_MS,
  type TestResult,
} from "../../lib/providerTest";
import { OrganizationPromptTab } from "../../components/PromptSettingsTab";
import { DiagnosticsPanel } from "../../components/DiagnosticsPanel";
import { PermissionsPanel } from "../../components/PermissionsPanel";
import { PlatformSettingsTab } from "../../components/PlatformSettingsTab";
import { NotificationPreferencesPanel } from "../../components/NotificationPreferencesPanel";
import { DeleteResourceButton } from "../../components/DeleteResourceButton";
import { PromptTemplatesPanel } from "../../components/PromptTemplatesPanel";
import { ModelLandscape } from "../../components/ModelLandscape";
import { ModelsCard, ProviderCard, type ModelGroup } from "../../components/AIModelTables";
import {
  AI_MODELS_USAGE_PATH,
  buildLandscape,
  providerColors,
  type AIModelWithUsage,
} from "../../lib/modelLandscape";
import { asThinkingLevel, thinkingLevelLabel } from "../../lib/thinking";
import { useProviderHealth } from "../../lib/useProviderHealth";
import type { PromptTemplate } from "../../lib/promptTemplates";
import { Select } from "../../components/Select";


// S-180: shared one-line status shown next to the pre-save Test buttons.
type TestState = "idle" | "testing" | "done";

function TestStatus({ state, result }: { readonly state: TestState; readonly result: TestResult | null }) {
  if (state === "testing") {
    return <output className="test-result pending">Testing…</output>;
  }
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

// resolveSettingsTab maps the requested tab onto a tab the caller may see:
// admins never get the standalone providers tab (it is merged into
// "ai-models"), non-admins never get the admin-only tabs. Extracted from
// SettingsPage for cognitive complexity (S-126 / S3776).
const ADMIN_ONLY_TABS: ReadonlySet<Tab> = new Set<Tab>([
  "ai-models",
  "users",
  "organization",
  "templates",
  "diagnostics",
  "platform",
]);

function resolveSettingsTab(tab: Tab, isAdmin: boolean): Tab {
  if (isAdmin) {
    return tab === "providers" ? "ai-models" : tab;
  }
  // S-PROMPT WP4: the organization prompt tier is platform-admin only
  // (mirrors requirePlatformAdmin on PUT /settings/prompt).
  // S-204: the standalone built-in-tools tab is gone — built-in tools
  // are managed on the unified Resources > Tools panel.
  return ADMIN_ONLY_TABS.has(tab) ? "providers" : tab;
}

function errorMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
}

function duplicateModelMessage(err: unknown): string {
  const detail = err instanceof Error ? err.message : "";
  return `Duplicate model: ${detail}`;
}

// S-103: DeleteResourceButton moved to components/DeleteResourceButton.tsx
// (shared with the S-204 tool configuration page).

// S-416: the tab list and bar live in components/SettingsTabs (shared with
// /settings/resources).
type Tab = SettingsTab;

// S-204 follow-up: Resources is no longer an in-page tab — it lives on
// real routes (/settings/resources + /settings/resources/<type>) so
// breadcrumb levels like "Resources" and "Tools" resolve instead of 404.

export default function SettingsPage() {
  const { user } = useAuth();
  const [tab, setTab] = useState<Tab>("providers");
  // S-416: /settings?tab=<id> opens that tab (the Resources page links
  // back this way); switching tabs keeps the address in step.
  useEffect(() => {
    const fromQuery = settingsTabFromQuery(window.location.search);
    // eslint-disable-next-line react-hooks/set-state-in-effect
    if (fromQuery) setTab(fromQuery);
  }, []);
  const selectTab = (next: Tab) => {
    setTab(next);
    window.history.replaceState(window.history.state, "", `/settings?tab=${next}`);
  };
  const isAdmin = isPlatformAdmin(user?.role);
  // WP6 (S-111): AI Models + Access are admin-only surfaces. The tab
  // buttons are not rendered for non-admins at all (not just disabled),
  // and the content render is gated again as defence in depth.
  // S-128: providers + AI models are merged into one admin "AI Models"
  // tab. Admins never get the standalone providers tab (it maps to the
  // merged hierarchy view); non-admins keep the read-only providers
  // list and never see the merged tab.
  const activeTab: Tab = resolveSettingsTab(tab, isAdmin);

  return (
    <AuthGate>
      <AppShell>
        <h1 className="page-title">Settings</h1>
        <SettingsTabs activeTab={activeTab} isAdmin={isAdmin} onSelect={selectTab} />

        {!isAdmin ? (
          <div className="notice" style={{ marginBottom: "var(--space-4)" }}>
            You are signed in as <strong>{user?.role ?? "user"}</strong>. Registering or changing providers and
            resources requires the <strong>platform_admin</strong> role.
          </div>
        ) : null}

        {renderTabContent(activeTab, isAdmin)}
      </AppShell>
    </AuthGate>
  );
}

// S-158: admin-managed prompt templates. S-214: refresh instead of a
// full page reload after mutations.
function PromptTemplatesTab() {
  const list = useApi<PromptTemplate[]>("/prompt-templates", 0);
  return (
    <PromptTemplatesPanel
      templates={list.data ?? []}
      loading={list.loading}
      onChanged={() => list.refresh()}
    />
  );
}

// ProvidersTab is the member view of the provider registry (admins get
// the AI models tab instead): read-only cards, no health probe (the
// probe is admin-only).
function ProvidersTab() {
  const providers = useApi<AIProvider[]>("/registry/ai-providers", 60000);
  const items = providers.data || [];

  return (
    <section>
      <div className="section-head">
        <h2>AI providers</h2>
      </div>
      {providers.error ? <div className="notice error">{providers.error}</div> : null}
      {items.length === 0 && !providers.loading ? (
        <EmptyState title="No AI providers registered" hint="Agents fall back to the platform default until a provider exists." />
      ) : (
        <div className="provider-cards provider-cards-grid">
          {items.map((p) => (
            <ProviderCard key={p.id} provider={p} models={[]} />
          ))}
        </div>
      )}
    </section>
  );
}

// S-401 — the admin AI models tab (design canvas "Settings, AI providers
// and models"): the model landscape beside the provider cards (health
// and probe latency), then one Models card with a table per provider.
// Pricing stays on the models (ADR-0010 D8); providers hold credentials.
function ModelHierarchyTab() {
  const { token } = useAuth();
  const providers = useApi<AIProvider[]>("/registry/ai-providers", 60000);
  const models = useApi<AIModelWithUsage[]>(AI_MODELS_USAGE_PATH, 60000);
  const [editingProvider, setEditingProvider] = useState<AIProvider | null>(null);
  const [creatingProvider, setCreatingProvider] = useState(false);
  const [editingModel, setEditingModel] = useState<AIModel | null>(null);
  const [creatingModel, setCreatingModel] = useState(false);
  const [report, setReport] = useState("");
  const { health, recheck } = useProviderHealth(providers.data ?? undefined, true);

  const providerList = providers.data || [];
  const modelList = models.data || [];
  const { groups, orphans } = groupModelsByProvider(providerList, modelList);
  const loading = providers.loading || models.loading;
  const landscape = useMemo(() => buildLandscape(providerList, modelList), [providerList, modelList]);
  const colors = useMemo(() => providerColors(providerList, modelList), [providerList, modelList]);
  const maxContext = Math.max(0, ...modelList.map((m) => m.context_window || 0));
  const modelGroups: ModelGroup[] = [
    ...groups.map((g) => ({
      id: g.provider.id,
      name: g.provider.name,
      color: colors.get(g.provider.id),
      models: g.models as AIModelWithUsage[],
    })),
    ...(orphans.length > 0
      ? [{ id: "unassigned", name: "Unassigned", models: orphans as AIModelWithUsage[] }]
      : []),
  ];

  async function deprecate(model: AIModel) {
    try {
      const rep = await apiPost<CascadeReport>(`/ai-models/${model.id}/deprecate`, token, {});
      setReport(formatCascadeReport(rep));
      models.refresh();
    } catch (err) {
      setReport(`Deprecate failed: ${err instanceof Error ? err.message : "unknown error"}`);
    }
  }

  async function deprecateProvider(p: AIProvider) {
    await apiPost(`/registry/ai-providers/${p.id}/deprecate`, token, {});
    providers.refresh();
  }

  function modelActions(m: AIModel) {
    return (
      <>
        <button type="button" className="btn btn-sm" onClick={() => setEditingModel(m)}>
          Edit
        </button>
        {m.status === "active" ? (
          <button
            type="button"
            className="btn btn-sm btn-danger"
            onClick={() => {
              deprecate(m);
            }}
          >
            Deprecate
          </button>
        ) : null}
        <DeleteAIModelButton
          model={m}
          onDeleted={() => {
            models.refresh();
          }}
        />
      </>
    );
  }

  function providerActions(p: AIProvider) {
    return (
      <>
        {p.status === "active" ? (
          <button
            type="button"
            className="btn btn-sm"
            onClick={() => recheck(p.id)}
            disabled={health[p.id]?.state === "checking"}
          >
            Recheck
          </button>
        ) : null}
        <button type="button" className="btn btn-sm" onClick={() => setEditingProvider(p)}>
          Edit
        </button>
        {p.status === "active" ? (
          <button
            type="button"
            className="btn btn-sm btn-danger"
            onClick={() => {
              deprecateProvider(p);
            }}
          >
            Deprecate
          </button>
        ) : null}
        <DeleteResourceButton
          path={`/registry/ai-providers/${p.id}`}
          name={p.name}
          onDeleted={() => {
            providers.refresh();
          }}
        />
      </>
    );
  }

  const empty = groups.length === 0 && orphans.length === 0 && !loading;

  return (
    <section className="ai-models">
      {report ? (
        <output className="notice" aria-live="polite" style={{ display: "block", marginBottom: "var(--space-4)" }}>
          {report}
          <button type="button" className="btn btn-sm" style={{ marginLeft: 8 }} onClick={() => setReport("")}>
            Dismiss
          </button>
        </output>
      ) : null}
      {providers.error ? <div className="notice error">{providers.error}</div> : null}
      {models.error ? <div className="notice error">{models.error}</div> : null}
      {empty ? (
        <EmptyState
          title="No AI models registered"
          hint="Register a provider (credential holder), then add its models. Models are the unit granted to users under Access."
          action={
            <button type="button" className="btn" onClick={() => setCreatingProvider(true)}>
              + Register provider
            </button>
          }
        />
      ) : null}
      {empty ? null : (
        <div className="ai-models-top">
          <section className="panel-card landscape-card" aria-labelledby="landscape-title">
            <div className="panel-card-head">
              <h2 id="landscape-title">Model landscape</h2>
              <span className="panel-card-sub">Hover or focus a dot for details.</span>
            </div>
            <div className="panel-card-body">
              <ModelLandscape landscape={landscape} />
            </div>
          </section>
          <section className="provider-cards" aria-labelledby="providers-title">
            <div className="provider-cards-head">
              <h2 id="providers-title">Providers</h2>
              <button type="button" className="btn btn-sm" onClick={() => setCreatingProvider(true)}>
                + Register provider
              </button>
            </div>
            {providerList.map((p) => (
              <ProviderCard
                key={p.id}
                provider={p}
                models={(groups.find((g) => g.provider.id === p.id)?.models ?? []) as AIModelWithUsage[]}
                health={health[p.id]}
                color={colors.get(p.id)}
                actions={providerActions(p)}
              />
            ))}
          </section>
        </div>
      )}
      <section className="models-section" aria-labelledby="models-title">
        <div className="section-head">
          <h2 id="models-title">
            Models <span className="section-count">{modelList.length}</span>
          </h2>
          <button type="button" className="btn btn-primary" onClick={() => setCreatingModel(true)}>
            + Register model
          </button>
        </div>
        {modelGroups.length > 0 ? (
          <ModelsCard groups={modelGroups} maxContext={maxContext} actions={modelActions} />
        ) : null}
      </section>
      {(creatingModel || editingModel) && (
        <AIModelModal
          model={editingModel}
          providers={providerList}
          onClose={() => {
            setCreatingModel(false);
            setEditingModel(null);
          }}
          onSaved={() => {
            setCreatingModel(false);
            setEditingModel(null);
            models.refresh();
          }}
        />
      )}
      {(creatingProvider || editingProvider) && (
        <ProviderModal
          provider={editingProvider}
          onClose={() => {
            setCreatingProvider(false);
            setEditingProvider(null);
          }}
          onSaved={(note) => {
            setCreatingProvider(false);
            setEditingProvider(null);
            providers.refresh();
            if (note) setReport(note);
          }}
        />
      )}
    </section>
  );
}

// DeleteAIModelButton mirrors DeleteResourceButton (S-103): plain delete
// first; on 409 in_use the shared ConfirmDialog lists affected users and
// agents (with slot) and the explicit second click retries with force.
function DeleteAIModelButton({ model, onDeleted }: { readonly model: AIModel; readonly onDeleted: () => void }) {
  const { token } = useAuth();
  const [usage, setUsage] = useState<ModelUsageEntry[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  async function attempt(force: boolean) {
    setBusy(true);
    setError("");
    try {
      await apiDelete(withForce(`/ai-models/${model.id}`, force), token);
      setUsage(null);
      onDeleted();
    } catch (err) {
      const conflict = inUseConflict(err);
      if (conflict) {
        setUsage(conflict);
      } else {
        setError(err instanceof Error ? err.message : "delete failed");
      }
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <button type="button" className="btn btn-sm btn-danger" disabled={busy} onClick={() => {
        attempt(false);
      }}>
        Delete
      </button>
      {error ? (
        <span className="notice error" role="alert" style={{ marginLeft: 8 }}>
          {error}
        </span>
      ) : null}
      {usage !== null ? (
        <ConfirmDialog
          title={`Delete “${model.display_name || model.model_name}”?`}
          body={formatInUseMessage(usage)}
          confirmLabel="Delete and revoke"
          onConfirm={async () => {
            await attempt(true);
          }}
          onClose={() => setUsage(null)}
        />
      ) : null}
    </>
  );
}

function AIModelModal({
  model,
  providers,
  onClose,
  onSaved,
}: {
  readonly model: AIModel | null;
  readonly providers: AIProvider[];
  readonly onClose: () => void;
  readonly onSaved: () => void;
}) {
  const { token } = useAuth();
  const [values, setValues] = useState<AIModelFormValues>(() => (model ? formFromAIModel(model) : emptyAIModelForm()));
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
      return <input value="" disabled placeholder="Loading models from provider…" />;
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

  return (
    <Modal title={model ? `Edit “${model.display_name || model.model_name}”` : "Register AI model"} onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel={model ? "Save changes" : "Register"}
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
              {testState === "testing" ? "Testing…" : "Test model"}
            </button>
            <TestStatus state={testState} result={testResult} />
          </>
        }
        onSubmit={async () => {
          setBusy(true);
          setError("");
          try {
            const body = buildAIModelPayload(values);
            if (model) {
              await apiPatch(`/ai-models/${model.id}`, token, body);
            } else {
              await apiPost("/ai-models", token, body);
            }
            onSaved();
          } catch (err) {
            // Field-named validation errors from the API (and the local
            // payload builder) surface verbatim — e.g.
            // "cached_input_per_1m in pricing must be numeric".
            const dup = isDuplicateModel(err);
            setError(dup ? duplicateModelMessage(err) : errorMessage(err, "save failed"));
            setBusy(false);
          }
        }}
      >
        <div className="field-row">
          <label className="field">
            <span>Provider (credential holder)</span>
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
                {metaState === "loading" ? "Fetching…" : "Fetch from provider"}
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
        {/* S-438/0082: thinking capability is declared here because
            providers expose no capability API, and the accepted values
            differ per model (GPT-6.1 Sol: low/medium/high/xhigh/max).
            The admin defines the list; the radio marks the model's
            default. Empty list = no thinking knob: reasoning_effort is
            never sent to this model (Albert incident guard). */}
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
            Top-level field: splits short vs long context pricing tiers (ADR-0010 D8). All four rates are required.
          </span>
        </label>
      </ModalForm>
    </Modal>
  );
}

// WP6 (S-111) — Access tab: platform role management + per-user AI model
// grants (ADR-0010 D3).
// Removals from the grant set are guarded server-side (409 in_use); the
// force retry is always an explicit second click so running agents are
// never silently orphaned (D9).
// Role changes are app-managed (PATCH /users/{id}/role): the last
// platform admin cannot be demoted (409 last_admin) and every change is
// audited server-side.
function UsersTab() {
  const { user: me } = useAuth();
  const users = useApi<AdminUser[]>("/users", 60000);
  const [selected, setSelected] = useState<AdminUser | null>(null);
  const [savedNote, setSavedNote] = useState("");
  const items = users.data || [];

  return (
    <section>
      <div className="section-head">
        <h2>Users</h2>
      </div>
      {users.error ? <div className="notice error">Could not load users: {users.error}</div> : null}
      {savedNote ? (
        <output className="notice" aria-live="polite">
          {savedNote}
        </output>
      ) : null}
      {items.length === 0 && !users.loading ? (
        <EmptyState title="No users found" hint="People appear here after they first sign in." />
      ) : (
        <div className="entity-list">
          {items.map((u) => (
            <div key={u.id} className="entity-row user-row">
              <div className="entity-main">
                <span className="entity-title">
                  {u.name || u.email}
                  {me?.id === u.id ? <span className="entity-meta"> (you)</span> : null}
                  <span className={`tag${u.role === PLATFORM_ADMIN_ROLE ? " tag-accent" : ""}`}>{roleLabel(u.role)}</span>
                </span>
                <span className="entity-meta">{u.email}</span>
              </div>
              <div className="entity-side user-row-actions">
                <RoleControl
                  user={u}
                  isSelf={me?.id === u.id}
                  onChanged={() => {
                    users.refresh();
                  }}
                />
                <button
                  type="button"
                  className="btn btn-sm"
                  onClick={() => {
                    setSavedNote("");
                    setSelected(u);
                  }}
                >
                  Manage models
                </button>
              </div>
            </div>
          ))}
        </div>
      )}
      {selected ? (
        <GrantDialog
          key={selected.id}
          user={selected}
          onClose={() => setSelected(null)}
          onSaved={() => {
            setSavedNote(`Model access saved for ${selected.name || selected.email}.`);
            setSelected(null);
          }}
        />
      ) : null}
    </section>
  );
}

// S-475: the platform role in words, not its code.
function roleLabel(role: string | undefined): string {
  if (role === PLATFORM_ADMIN_ROLE) return "Platform admin";
  if (role === "user" || !role) return "Member";
  return role;
}

// RoleControl promotes/demotes a user's Layer-1 platform role.
// Every change goes through an explicit confirm dialog; the server's
// 409 last_admin guard is surfaced as a plain-language message.
function RoleControl({
  user,
  isSelf,
  onChanged,
}: {
  readonly user: AdminUser;
  readonly isSelf: boolean;
  readonly onChanged: () => void;
}) {
  const { token } = useAuth();
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const isAdminUser = user.role === PLATFORM_ADMIN_ROLE;
  const targetRole = isAdminUser ? "user" : PLATFORM_ADMIN_ROLE;

  async function apply() {
    setBusy(true);
    setError("");
    try {
      await apiPatch(`/users/${user.id}/role`, token, { role: targetRole });
      setConfirming(false);
      onChanged();
    } catch (err) {
      setConfirming(false);
      if (err instanceof ApiError && err.status === 409) {
        setError("Last platform admin — demoting this account would lock everyone out.");
      } else {
        setError(errorMessage(err, "role change failed"));
      }
    } finally {
      setBusy(false);
    }
  }

  const label = isAdminUser ? "Demote" : "Make admin";
  let confirmBody: string;
  if (isSelf) {
    confirmBody = "You are changing your OWN role. You will lose access to this admin surface immediately.";
  } else if (isAdminUser) {
    confirmBody = `Remove platform admin from ${user.name || user.email}? They keep their squads, agents and model grants.`;
  } else {
    confirmBody = `Give ${user.name || user.email} full platform admin (user management, model grants, registry writes)?`;
  }

  return (
    <>
      <button
        type="button"
        className={`btn btn-sm${isAdminUser ? " btn-danger" : ""}`}
        disabled={busy}
        onClick={() => setConfirming(true)}
      >
        {label}
      </button>
      {error ? (
        <span className="notice error" role="alert" style={{ marginLeft: 8 }}>
          {error}
        </span>
      ) : null}
      {confirming ? (
        <ConfirmDialog
          title={`${label} ${user.name || user.email}?`}
          body={confirmBody}
          confirmLabel={label}
          onConfirm={async () => {
            await apply();
          }}
          onClose={() => setConfirming(false)}
        />
      ) : null}
    </>
  );
}

// S-475: model access is a dialog with a compact checklist; the footer
// counts what will change, and Save closes it.
function GrantDialog({
  user,
  onClose,
  onSaved,
}: {
  readonly user: AdminUser;
  readonly onClose: () => void;
  readonly onSaved: () => void;
}) {
  const { token } = useAuth();
  const allModels = useApi<AIModel[]>("/ai-models?status=active", 60000);
  const granted = useApi<AIModel[]>(`/users/${user.id}/models`, 0);
  const [desired, setDesired] = useState<string[] | null>(null);
  const [usage, setUsage] = useState<ModelUsageEntry[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const who = user.name || user.email;

  const currentIds = granted.data ? grantedModelIds(granted.data) : [];
  const effective = desired ?? currentIds;
  const diff = desired === null ? { added: [], removed: [] } : grantDiff(currentIds, desired);
  const dirty = diff.added.length + diff.removed.length > 0;

  function toggle(modelId: string) {
    setDesired((d) => {
      const base = d ?? currentIds;
      return base.includes(modelId) ? base.filter((id) => id !== modelId) : [...base, modelId];
    });
  }

  async function save(force: boolean) {
    setBusy(true);
    setError("");
    try {
      await apiPut(withForce(`/users/${user.id}/models`, force), token, { model_ids: effective });
      setUsage(null);
      onSaved();
    } catch (err) {
      const conflict = inUseConflict(err);
      if (conflict && !force) {
        setUsage(conflict);
      } else {
        setError(err instanceof Error ? err.message : "save failed");
      }
    } finally {
      setBusy(false);
    }
  }

  const models = allModels.data || [];
  const footer = (
    <>
      <span className="entity-meta grant-summary">
        {dirty
          ? `${diff.added.length} adding · ${diff.removed.length} removing`
          : `${effective.length} of ${models.length} granted`}
      </span>
      <button type="button" className="btn" onClick={onClose}>
        Cancel
      </button>
      <button
        type="button"
        className="btn btn-primary"
        disabled={!dirty || busy || granted.loading}
        onClick={() => {
          save(false);
        }}
      >
        Save grants
      </button>
    </>
  );

  return (
    <Modal title={`Models for ${who}`} onClose={onClose} footer={footer}>
      <p className="modal-intro">{who} can choose these models for the agents in their squads.</p>
      {granted.error ? <div className="notice error">{granted.error}</div> : null}
      {allModels.error ? <div className="notice error">{allModels.error}</div> : null}
      {error ? (
        <div className="notice error" role="alert">
          {error}
        </div>
      ) : null}
      {models.length === 0 && !allModels.loading ? (
        <EmptyState title="No active AI models" hint="Register models under AI Models first." />
      ) : (
        <ul className="grant-list">
          {models.map((m) => (
            <li key={m.id}>
              <label className="grant-row">
                <input
                  type="checkbox"
                  checked={effective.includes(m.id)}
                  onChange={() => toggle(m.id)}
                  disabled={busy}
                />
                <span className="grant-name">{m.display_name || m.model_name}</span>
                <span className="grant-id">{m.model_name}</span>
                <span className="grant-caps">
                  {m.supports_tools ? <span className="tag">tools</span> : null}
                  {m.supports_vision ? <span className="tag">vision</span> : null}
                </span>
              </label>
            </li>
          ))}
        </ul>
      )}
      {usage !== null ? (
        <ConfirmDialog
          title={`Remove grants for ${who}?`}
          body={formatInUseMessage(usage)}
          confirmLabel="Revoke and converge keys"
          onConfirm={async () => {
            await save(true);
          }}
          onClose={() => setUsage(null)}
        />
      ) : null}
    </Modal>
  );
}

function ProviderModal({
  provider,
  onClose,
  onSaved,
}: {
  readonly provider: AIProvider | null;
  readonly onClose: () => void;
  // note: the gateway outcome of an edit (S-430), shown after the save.
  readonly onSaved: (note?: string) => void;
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

  return (
    <Modal title={provider ? `Edit provider “${provider.name}”` : "Register AI provider"} onClose={onClose}>
      <ModalForm
        busy={busy}
        error={error}
        submitLabel={provider ? "Save changes" : "Register"}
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
              {testState === "testing" ? "Testing…" : "Test connection"}
            </button>
            <TestStatus state={testState} result={testResult} />
          </>
        }
        onSubmit={async () => {
          setBusy(true);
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
              await apiPost("/registry/ai-providers", token, body);
              onSaved();
            }
          } catch (err) {
            setError(err instanceof Error ? err.message : "save failed");
            setBusy(false);
          }
        }}
      >
        <div className="field-row">
          <label className="field">
            <span>Name</span>
            <input value={name} onChange={(e) => setName(e.target.value)} placeholder="openai-prod" autoFocus />
          </label>
          <label className="field">
            <span>Kind</span>
            {/* S-132: dropdown of known API kinds instead of free text. */}
            <Select value={kind} onChange={setKind} options={kindOptionsFor(provider?.kind)} />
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
            placeholder={
              provider?.has_api_key
                ? formatMaskedApiKey(provider.api_key_masked)
                : "Paste API key (stored as a Kubernetes Secret)"
            }
          />
          <small className="field-hint">
            {provider?.has_api_key
              ? "Stored as a Kubernetes Secret by the platform. Leave blank to keep the current key."
              : "Stored as a Kubernetes Secret by the platform — no manual kubectl needed."}
          </small>
        </label>
      </ModalForm>
    </Modal>
  );
}

// S-189/S3776: content dispatch extracted from SettingsPage.
function renderTabContent(activeTab: Tab, isAdmin: boolean) {
  if (isAdmin) {
    switch (activeTab) {
      case "ai-models":
        return <ModelHierarchyTab />;
      case "users":
        return <UsersTab />;
      case "organization":
        return <OrganizationPromptTab />;
      case "templates":
        return <PromptTemplatesTab />;
      case "diagnostics":
        return <DiagnosticsPanel />;
      case "platform":
        return <PlatformSettingsTab />;
      case "permissions":
        return <PermissionsPanel isAdmin />;
      case "notifications":
        return <NotificationPreferencesPanel />;
      default:
        return null;
    }
  }
  if (activeTab === "providers") {
    return <ProvidersTab />;
  }
  if (activeTab === "notifications") {
    return <NotificationPreferencesPanel />;
  }
  // TG-8 slice D: owner-facing approval surfaces (server scopes by caller).
  if (activeTab === "permissions") {
    return <PermissionsPanel isAdmin={false} />;
  }
  return null;
}
