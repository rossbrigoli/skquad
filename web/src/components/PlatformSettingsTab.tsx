"use client";

// S-219: Platform settings tab. Formerly the "Scaling" tab — it had
// grown past scaling alone (embedder runtime joined in S-212), so the
// two panels are merged into ONE form with a single Save button. On
// save, the form is diffed against the loaded current values and a
// single PUT /admin/settings carries ONLY the changed settings
// (see lib/platformSettings.ts). The per-section Save buttons of the
// old IdleScaleToZeroPanel / EmbedderRuntimePanel are gone.

import { useEffect, useMemo, useState } from "react";
import { ApiError } from "../lib/api";
import { useAuth } from "../lib/auth";
import {
  type AgentResourceField,
  type AgentResourcesSettings,
  defaultAgentResources,
} from "../lib/agentResources";
import {
  DEFAULT_EMBEDDER_RUNTIME,
  EMBEDDER_RUNTIMES,
  RUNTIME_LABELS,
} from "../lib/embedderRuntime";
import { DEFAULT_IDLE_SCALE_TO_ZERO_MINUTES } from "../lib/idleScaleToZero";
import { Loading } from "./Loading";
import { DriftReportsPanel } from "./DriftReportsPanel";
import {
  type PlatformSettingsChanges,
  type PlatformSettingsCurrent,
  type PlatformSettingsFormValues,
  diffPlatformSettings,
  formatGatewayKeysResult,
  formatGatewayModelsResult,
  formFromPlatformSettings,
  hasPlatformSettingsChanges,
  loadPlatformSettings,
  reconcileGatewayKeys,
  reconcileGatewayModels,
  savePlatformSettingsChanges,
} from "../lib/platformSettings";
import { Select } from "./Select";

// describeSaved renders the post-save confirmation for the keys that
// were actually sent.
function describeSaved(changes: PlatformSettingsChanges): string {
  const parts: string[] = [];
  if (changes.idle_scale_to_zero_minutes !== undefined) {
    parts.push(`agents sleep after ${changes.idle_scale_to_zero_minutes} minute(s) without activity`);
  }
  if (changes.embedder_runtime !== undefined) {
    parts.push(
      changes.embedder_runtime === "auto"
        ? "the embedder uses whatever GPU it detects (CPU if none)"
        : `the embedder rolls onto the ${changes.embedder_runtime.toUpperCase()} runtime`,
    );
  }
  if (changes.agent_resources !== undefined) {
    const r = changes.agent_resources;
    parts.push(
      `agents get ${r.cpu_request} CPU request / ${r.cpu_limit} limit, ${r.memory_request} memory request / ${r.memory_limit} limit`,
    );
  }
  return `Saved: ${parts.join("; ")}.`;
}

// RESOURCE_FIELDS drives the S-287 agent resources inputs: the
// form key, its visible label, a unit hint, and the stable aria-label.
const RESOURCE_FIELDS: { key: AgentResourceField; label: string; placeholder: string; aria: string }[] = [
  { key: "cpu_request", label: "CPU request", placeholder: "e.g. 100m", aria: "Agent CPU request" },
  { key: "cpu_limit", label: "CPU limit", placeholder: "e.g. 500m", aria: "Agent CPU limit" },
  {
    key: "memory_request",
    label: "Memory request",
    placeholder: "e.g. 128Mi",
    aria: "Agent memory request",
  },
  {
    key: "memory_limit",
    label: "Memory limit",
    placeholder: "e.g. 512Mi",
    aria: "Agent memory limit",
  },
];

export function PlatformSettingsTab() {
  const { token, mode } = useAuth();
  const authedToken = mode === "oidc" ? "" : token;
  const [current, setCurrent] = useState<PlatformSettingsCurrent | null>(null);
  const [form, setForm] = useState<PlatformSettingsFormValues>(() =>
    formFromPlatformSettings({
      idleMinutes: DEFAULT_IDLE_SCALE_TO_ZERO_MINUTES,
      embedderRuntime: DEFAULT_EMBEDDER_RUNTIME,
      agentResources: defaultAgentResources(),
    }),
  );
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [note, setNote] = useState("");
  const [error, setError] = useState("");
  // S-351: gateway reconcile buttons keep their own note/error lane so
  // a reconcile result never collides with the Save form's messages.
  const [reconciling, setReconciling] = useState<"keys" | "models" | null>(null);
  const [gwNote, setGwNote] = useState("");
  const [gwError, setGwError] = useState("");

  useEffect(() => {
    let cancelled = false;
    // eslint-disable-next-line react-hooks/set-state-in-effect -- fetch-on-mount loading flag; same pattern as NotificationPreferencesPanel
    setLoading(true);
    void (async () => {
      try {
        const value = await loadPlatformSettings(authedToken);
        if (!cancelled) {
          setCurrent(value);
          setForm(formFromPlatformSettings(value));
        }
      } catch (err) {
        if (!cancelled) {
          setError(err instanceof Error ? `Load failed: ${err.message}` : "Load failed.");
        }
      } finally {
        if (!cancelled) setLoading(false);
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [authedToken]);

  // diff drives both the disabled state and the change summary. Errors
  // are only surfaced after a save attempt (see submit) so typing a
  // partial number doesn't shout mid-edit.
  const diff = useMemo(
    () =>
      diffPlatformSettings(
        current ?? {
          idleMinutes: -1,
          embedderRuntime: DEFAULT_EMBEDDER_RUNTIME,
          agentResources: defaultAgentResources(),
        },
        form,
      ),
    [current, form],
  );
  const dirty = current !== null && hasPlatformSettingsChanges(diff.changes);

  async function submit() {
    if (!current) return;
    const { changes, errors } = diffPlatformSettings(current, form);
    if (errors.length > 0) {
      setError(errors.join(" "));
      return;
    }
    if (!hasPlatformSettingsChanges(changes)) {
      setError("");
      setNote("Nothing to save — no settings changed.");
      return;
    }
    setSaving(true);
    setError("");
    setNote("");
    try {
      const updated = await savePlatformSettingsChanges(authedToken, current, changes);
      setCurrent(updated);
      setForm(formFromPlatformSettings(updated));
      setNote(describeSaved(changes));
    } catch (err) {
      setError(err instanceof ApiError ? `Save failed: ${err.message}` : "Save failed.");
    } finally {
      setSaving(false);
    }
  }

  // runReconcile drives the S-351 gateway convergence buttons. Both
  // endpoints are idempotent; the formatted summary (or the ApiError
  // detail) is rendered inline in the card.
  async function runReconcile(which: "keys" | "models") {
    setReconciling(which);
    setGwNote("");
    setGwError("");
    try {
      const message =
        which === "keys"
          ? formatGatewayKeysResult(await reconcileGatewayKeys(authedToken))
          : formatGatewayModelsResult(await reconcileGatewayModels(authedToken));
      setGwNote(message);
    } catch (err) {
      setGwError(err instanceof ApiError ? `Reconcile failed: ${err.message}` : "Reconcile failed.");
    } finally {
      setReconciling(null);
    }
  }

  return (
    <section className="platform-settings">
      {/* S-475: Save sits by the heading, where it is seen; it saves the
          three settings cards (gateway and drift act on their own). */}
      <div className="section-head">
        <h2>Platform</h2>
        <div className="section-head-actions">
          {loading && <Loading>Loading settings…</Loading>}
          {dirty ? <span className="entity-meta">Unsaved changes</span> : null}
          <button
            type="button"
            className="btn btn-primary"
            disabled={loading || saving || !dirty}
            onClick={() => {
              void submit();
            }}
          >
            {saving ? <Loading>Saving…</Loading> : "Save"}
          </button>
        </div>
      </div>
      {error ? (
        <p className="notice error" role="alert">
          {error}
        </p>
      ) : null}
      {note ? <output className="notice" aria-live="polite">{note}</output> : null}

      <div className="card settings-card platform-card">
        <h3>Scaling</h3>
        <p className="field-hint">
          An agent goes to sleep after this many minutes with no activity: no task running, no chat turn in
          progress, nothing waiting in its queue. Agents with their own idle timeout keep it; this is the
          default for the rest. Saving applies it to every agent straight away.
        </p>
        <label className="field field-inline" style={{ marginBottom: 0 }}>
          <span>Sleep after</span>
          <span className="input-with-unit">
            <input
              className="input-num"
              aria-label="Sleep after minutes without activity"
              value={form.idleMinutes}
              onChange={(e) => {
                setForm((f) => ({ ...f, idleMinutes: e.target.value.replace(/\D/g, "") }));
                setNote("");
                setError("");
              }}
              inputMode="numeric"
              maxLength={4}
              disabled={loading || saving}
            />
            <span className="input-unit">minutes without activity</span>
          </span>
        </label>
        {current !== null ? (
          <p className="field-hint">Current platform setting: {current.idleMinutes} minute(s).</p>
        ) : null}
      </div>

      <div className="card settings-card platform-card">
        <h3>Embedder runtime</h3>
        <p className="field-hint">
          Compute backend for the memory-embedding model (llama.cpp + Qwen3-Embedding-0.6B). Auto
          selects by GPU vendor: NVIDIA → CUDA, AMD/Intel → Vulkan, no GPU → CPU. An explicit choice
          overrides detection. Saving restarts the embedder once; nothing else is redeployed.
        </p>
        <label className="field field-select-narrow" style={{ marginBottom: 0 }}>
          <span>Runtime</span>
          <Select
            aria-label="Embedder compute runtime"
            value={form.embedderRuntime}
            onChange={(v) => {
              setForm((f) => ({ ...f, embedderRuntime: v as PlatformSettingsFormValues["embedderRuntime"] }));
              setNote("");
              setError("");
            }}
            disabled={loading || saving}
            options={EMBEDDER_RUNTIMES.map((r) => ({ value: r, label: RUNTIME_LABELS[r] }))}
          />
        </label>
        {current !== null ? (
          <p className="field-hint">Current platform setting: {RUNTIME_LABELS[current.embedderRuntime]}.</p>
        ) : null}
      </div>

      <div className="card settings-card platform-card">
        <h3>Agent resources</h3>
        <p className="field-hint">
          CPU and memory each agent is guaranteed (request) and may use at most (limit). CPU like 250m
          (a quarter of a core) or 0.5; memory like 256Mi or 1Gi. A request cannot exceed its limit.
          Saving restarts running agents with the new resources.
        </p>
        <div className="resource-grid">
          {RESOURCE_FIELDS.map((f) => (
            <label className="field" key={f.key} style={{ marginBottom: 0 }}>
              <span>{f.label}</span>
              <input
                className="input-qty"
                aria-label={f.aria}
                value={form.agentResources[f.key]}
                placeholder={f.placeholder}
                onChange={(e) => {
                  setForm((prev) => ({
                    ...prev,
                    agentResources: {
                      ...prev.agentResources,
                      [f.key]: e.target.value,
                    } as AgentResourcesSettings,
                  }));
                  setNote("");
                  setError("");
                }}
                disabled={loading || saving}
              />
            </label>
          ))}
        </div>
        {current !== null ? (
          <p className="field-hint">
            Current platform setting: {current.agentResources.cpu_request} /{" "}
            {current.agentResources.cpu_limit} CPU, {current.agentResources.memory_request} /{" "}
            {current.agentResources.memory_limit} memory.
          </p>
        ) : null}
      </div>

      <div className="card settings-card platform-card">
        <h3>Gateway convergence</h3>
        <p className="field-hint">
          Repair drift between skquad&apos;s state and the LLM gateway. Reconcile keys converges every
          agent&apos;s gateway virtual key with its current grants; reconcile models registers active
          models missing from the gateway, re-keys stale credentials, and removes gateway entries
          left behind under an active model&apos;s name or by a deprecated model (the result lists what
          it removed). Both are idempotent and safe to re-run.
        </p>
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <button
            type="button"
            className="btn"
            disabled={reconciling !== null}
            onClick={() => {
              void runReconcile("keys");
            }}
          >
            {reconciling === "keys" ? <Loading>Reconciling…</Loading> : "Reconcile gateway keys"}
          </button>
          <button
            type="button"
            className="btn"
            disabled={reconciling !== null}
            onClick={() => {
              void runReconcile("models");
            }}
          >
            {reconciling === "models" ? <Loading>Reconciling…</Loading> : "Reconcile gateway models"}
          </button>
        </div>
        {gwError ? (
          <p className="notice error" role="alert">
            {gwError}
          </p>
        ) : null}
        {gwNote ? <p className="field-hint">{gwNote}</p> : null}
      </div>
      <DriftReportsPanel />
    </section>
  );
}
