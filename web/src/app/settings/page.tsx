"use client";

import { Suspense, useEffect, useMemo, useState } from "react";
import { useSearchParams } from "next/navigation";
import { SettingsTabs, resolveSettingsTab, settingsTabFromQuery, type SettingsTab } from "../../components/SettingsTabs";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { EmptyState } from "../../components/EmptyState";
import { Loading } from "../../components/Loading";
import { AIModelModal, ProviderModal } from "../../components/ModelRegistration";
import { useAuth } from "../../lib/auth";
import { useApi } from "../../lib/useApi";
import {
  apiDelete,
  apiPatch,
  apiPost,
  apiPut,
  ApiError,
  type AIProvider,
} from "../../lib/api";
import {
  formatCascadeReport,
  formatInUseMessage,
  grantedModelIds,
  grantDiff,
  groupModelsByProvider,
  inUseConflict,
  isPlatformAdmin,
  PLATFORM_ADMIN_ROLE,
  withForce,
  type AIModel,
  type AdminUser,
  type CascadeReport,
  type ModelUsageEntry,
} from "../../lib/aimodels";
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
import { useProviderHealth } from "../../lib/useProviderHealth";
import type { PromptTemplate } from "../../lib/promptTemplates";

function errorMessage(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback;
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
  return (
    <Suspense fallback={<Loading block>Loading settings…</Loading>}>
      <SettingsContent />
    </Suspense>
  );
}

function SettingsContent() {
  const { user } = useAuth();
  const requestedTab = settingsTabFromQuery(useSearchParams().toString()) ?? "providers";
  const [tab, setTab] = useState<Tab>(requestedTab);
  // The sidebar can change the query without remounting this page.
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setTab(requestedTab);
  }, [requestedTab]);
  const selectTab = (next: Tab) => {
    setTab(next);
    window.history.replaceState(null, "", `/settings?tab=${next}`);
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
    <>
      <h1 className="page-title">Settings</h1>
      <SettingsTabs activeTab={activeTab} isAdmin={isAdmin} onSelect={selectTab} />

      {!isAdmin ? (
        <div className="notice" style={{ marginBottom: "var(--space-4)" }}>
          You are signed in as <strong>{user?.role ?? "user"}</strong>. Registering or changing providers and
          resources requires the <strong>platform_admin</strong> role.
        </div>
      ) : null}

      {renderTabContent(activeTab, isAdmin)}
    </>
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
  if (providers.loading && !providers.data) return <Loading block>Loading AI providers…</Loading>;
  const items = providers.data || [];

  return (
    <section>
      <div className="section-head">
        <h2>AI providers</h2>
      </div>
      {providers.error ? <div className="notice error">{providers.error}</div> : null}
      {items.length === 0 ? (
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

  const providerList = useMemo(() => providers.data ?? [], [providers.data]);
  const modelList = useMemo(() => models.data ?? [], [models.data]);
  const { groups, orphans } = groupModelsByProvider(providerList, modelList);
  const landscape = useMemo(() => buildLandscape(providerList, modelList), [providerList, modelList]);
  const colors = useMemo(() => providerColors(providerList, modelList), [providerList, modelList]);
  if ((providers.loading && !providers.data) || (models.loading && !models.data)) {
    return <Loading block>Loading providers and models…</Loading>;
  }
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

  const empty = groups.length === 0 && orphans.length === 0;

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
          hint="Register a provider and add a model. Then open Users and choose Manage models to grant access."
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
        {busy && usage === null ? <Loading>Deleting…</Loading> : "Delete"}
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
  if (users.loading && !users.data) return <Loading block>Loading users…</Loading>;
  const items = users.data || [];

  return (
    <section>
      <div className="section-head">
        <h2>Users</h2>
      </div>
      {users.error ? (
        <div className="notice error">
          Could not load users: {users.error}. (The control-plane needs the admin <code>GET /users</code> endpoint — see
          WP6 report.)
        </div>
      ) : null}
      {items.length === 0 ? (
        <EmptyState title="No users found" hint="Users appear here after their first OIDC sign-in." />
      ) : (
        <div className="entity-list">
          {items.map((u) => (
            <div key={u.id} className="entity-row">
              <div className="entity-main">
                <span className="entity-title">
                  {u.name || u.email}
                  {me?.id === u.id ? <span className="entity-meta"> (you)</span> : null}
                </span>
                <span className="entity-meta">
                  {u.email} · role {u.role}
                </span>
              </div>
              <div className="entity-side" style={{ display: "flex", gap: 8, alignItems: "center" }}>
                <RoleControl
                  user={u}
                  isSelf={me?.id === u.id}
                  onChanged={() => {
                    users.refresh();
                  }}
                />
                <button
                  type="button"
                  className={`btn btn-sm${selected?.id === u.id ? " btn-primary" : ""}`}
                  onClick={() => setSelected(selected?.id === u.id ? null : u)}
                >
                  {selected?.id === u.id ? "Hide models" : "Manage models"}
                </button>
              </div>
            </div>
          ))}
        </div>
      )}
      {selected ? <GrantEditor key={selected.id} user={selected} /> : null}
    </section>
  );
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

function GrantEditor({ user }: { readonly user: AdminUser }) {
  const { token } = useAuth();
  const allModels = useApi<AIModel[]>("/ai-models?status=active", 60000);
  const granted = useApi<AIModel[]>(`/users/${user.id}/models`, 0);
  const [desired, setDesired] = useState<string[] | null>(null);
  const [usage, setUsage] = useState<ModelUsageEntry[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [savedNote, setSavedNote] = useState("");

  const currentIds = granted.data ? grantedModelIds(granted.data) : [];
  const effective = desired ?? currentIds;
  const dirty = desired !== null && grantDiff(currentIds, desired).added.length + grantDiff(currentIds, desired).removed.length > 0;

  function toggle(modelId: string) {
    setDesired((d) => {
      const base = d ?? currentIds;
      return base.includes(modelId) ? base.filter((id) => id !== modelId) : [...base, modelId];
    });
    setSavedNote("");
  }

  async function save(force: boolean) {
    setBusy(true);
    setError("");
    try {
      await apiPut(withForce(`/users/${user.id}/models`, force), token, { model_ids: effective });
      setUsage(null);
      setDesired(null);
      setSavedNote("Grants saved and virtual keys converged.");
      granted.refresh();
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

  if ((allModels.loading && !allModels.data) || (granted.loading && !granted.data)) {
    return <Loading block>{`Loading model grants for ${user.name || user.email}…`}</Loading>;
  }
  const models = allModels.data || [];
  const diff = desired === null ? { added: [], removed: [] } : grantDiff(currentIds, desired);

  return (
    <div className="card" style={{ marginTop: "var(--space-4)" }}>
      <div className="section-head">
        <h2>Models granted to {user.name || user.email}</h2>
      </div>
      {granted.error ? <div className="notice error">{granted.error}</div> : null}
      {allModels.error ? <div className="notice error">{allModels.error}</div> : null}
      {savedNote ? <output className="notice" aria-live="polite">{savedNote}</output> : null}
      {error ? <div className="notice error" role="alert">{error}</div> : null}
      {models.length === 0 ? (
        <EmptyState title="No active AI models" hint="Register models under AI Models first." />
      ) : (
        <div className="entity-list">
          {models.map((m) => (
            <div key={m.id} className="entity-row">
              <label className="entity-main" style={{ display: "flex", alignItems: "center", gap: 10, cursor: "pointer" }}>
                <input
                  type="checkbox"
                  checked={effective.includes(m.id)}
                  onChange={() => toggle(m.id)}
                  disabled={busy}
                />
                <span className="entity-title">{m.display_name || m.model_name}</span>
                <span className="entity-meta">
                  {m.model_name} · {m.supports_tools ? "tools ✓" : "no tools"} ·{" "}
                  {m.supports_vision ? "vision ✓" : "no vision"}
                </span>
              </label>
            </div>
          ))}
        </div>
      )}
      <div style={{ marginTop: "var(--space-4)", display: "flex", gap: 8, alignItems: "center" }}>
        <button
          type="button"
          className="btn btn-primary"
          disabled={!dirty || busy || granted.loading}
          onClick={() => {
              save(false);
            }}
        >
          {busy && usage === null ? <Loading>Saving grants…</Loading> : "Save grants"}
        </button>
        {dirty ? (
          <span className="entity-meta">
            {diff.added.length} adding · {diff.removed.length} removing
          </span>
        ) : null}
      </div>
      {usage !== null ? (
        <ConfirmDialog
          title={`Remove grants for ${user.name || user.email}?`}
          body={formatInUseMessage(usage)}
          confirmLabel="Revoke and converge keys"
          onConfirm={async () => {
            await save(true);
          }}
          onClose={() => setUsage(null)}
        />
      ) : null}
    </div>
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
