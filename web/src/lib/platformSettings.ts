// S-219: Platform settings tab — one Save button for ALL platform
// settings (idle scale-to-zero + embedder runtime). The tab diffs the
// form against the loaded current values and sends a single PUT
// /admin/settings containing ONLY the settings that actually changed —
// no blanket PUT of unchanged values. The control-plane PUT accepts
// partial bodies (pointer fields; absent fields are left untouched), so
// the diff maps directly onto the wire format.

import { apiGet, apiPost, apiPut } from "./api";
import {
  type AgentResourcesSettings,
  normalizeAgentResources,
  validateAgentResources,
} from "./agentResources";
import {
  DEFAULT_EMBEDDER_RUNTIME,
  type EmbedderRuntime,
  validateEmbedderRuntime,
} from "./embedderRuntime";
import {
  DEFAULT_IDLE_SCALE_TO_ZERO_MINUTES,
  parseIdleMinutesInput,
} from "./idleScaleToZero";

// PlatformSettingsCurrent is the persisted platform settings block.
export type PlatformSettingsCurrent = {
  idleMinutes: number;
  embedderRuntime: EmbedderRuntime;
  agentResources: AgentResourcesSettings;
};

// PlatformSettingsFormValues mirrors the tab form (raw text for the
// minutes input so mid-typing states are representable).
export type PlatformSettingsFormValues = {
  idleMinutes: string;
  embedderRuntime: EmbedderRuntime;
  agentResources: AgentResourcesSettings;
};

// PlatformSettingsChanges is the wire payload: only changed keys.
export type PlatformSettingsChanges = {
  idle_scale_to_zero_minutes?: number;
  embedder_runtime?: EmbedderRuntime;
  agent_resources?: AgentResourcesSettings;
};

export type PlatformSettingsDiff = {
  changes: PlatformSettingsChanges;
  errors: string[];
};

// normalizeEmbedderRuntime coerces a stored value to a known runtime,
// falling back to the default (mirrors fetchEmbedderRuntime).
export function normalizeEmbedderRuntime(raw: string | undefined): EmbedderRuntime {
  const lowered = (raw ?? DEFAULT_EMBEDDER_RUNTIME).toLowerCase() as EmbedderRuntime;
  return validateEmbedderRuntime(lowered) ? DEFAULT_EMBEDDER_RUNTIME : lowered;
}

export function formFromPlatformSettings(current: PlatformSettingsCurrent): PlatformSettingsFormValues {
  return {
    idleMinutes: String(current.idleMinutes),
    embedderRuntime: current.embedderRuntime,
    agentResources: { ...current.agentResources },
  };
}

// diffPlatformSettings validates the form and produces the minimal
// change set: a key is included only when its parsed value differs from
// the current persisted value. Invalid input yields an error and never a
// change entry.
export function diffPlatformSettings(
  current: PlatformSettingsCurrent,
  form: PlatformSettingsFormValues,
): PlatformSettingsDiff {
  const changes: PlatformSettingsChanges = {};
  const errors: string[] = [];

  const { value: minutes, error: minutesError } = parseIdleMinutesInput(form.idleMinutes);
  if (minutesError) {
    errors.push(minutesError);
  } else if (minutes === null) {
    errors.push("Enter a number of minutes.");
  } else if (minutes !== current.idleMinutes) {
    changes.idle_scale_to_zero_minutes = minutes;
  }

  const runtimeError = validateEmbedderRuntime(form.embedderRuntime);
  if (runtimeError) {
    errors.push(runtimeError);
  } else if (form.embedderRuntime !== current.embedderRuntime) {
    changes.embedder_runtime = form.embedderRuntime;
  }

  // S-287: the four agent resource fields are validated as one unit
  // and sent as one block only when any field differs from current.
  const resourceErrors = validateAgentResources(form.agentResources);
  if (resourceErrors.length > 0) {
    errors.push(...resourceErrors);
  } else if (
    form.agentResources.cpu_request !== current.agentResources.cpu_request ||
    form.agentResources.cpu_limit !== current.agentResources.cpu_limit ||
    form.agentResources.memory_request !== current.agentResources.memory_request ||
    form.agentResources.memory_limit !== current.agentResources.memory_limit
  ) {
    changes.agent_resources = { ...form.agentResources };
  }

  return { changes, errors };
}

export function hasPlatformSettingsChanges(changes: PlatformSettingsChanges): boolean {
  return (
    changes.idle_scale_to_zero_minutes !== undefined ||
    changes.embedder_runtime !== undefined ||
    changes.agent_resources !== undefined
  );
}

// loadPlatformSettings fetches the whole platform settings block in one
// GET (both settings live on the same endpoint).
export async function loadPlatformSettings(token: string): Promise<PlatformSettingsCurrent> {
  const res = await apiGet<{
    idle_scale_to_zero_minutes?: number;
    embedder_runtime?: string;
    agent_resources?: Partial<AgentResourcesSettings>;
  }>("/admin/settings", token);
  return {
    idleMinutes: res.idle_scale_to_zero_minutes ?? DEFAULT_IDLE_SCALE_TO_ZERO_MINUTES,
    embedderRuntime: normalizeEmbedderRuntime(res.embedder_runtime),
    agentResources: normalizeAgentResources(res.agent_resources),
  };
}

// savePlatformSettingsChanges sends ONE PUT with only the changed keys
// and returns the updated current values merged over `current` (the
// control-plane echoes back just the keys it applied).
export async function savePlatformSettingsChanges(
  token: string,
  current: PlatformSettingsCurrent,
  changes: PlatformSettingsChanges,
): Promise<PlatformSettingsCurrent> {
  if (!hasPlatformSettingsChanges(changes)) {
    throw new Error("Nothing to save — no settings changed.");
  }
  const res = await apiPut<{
    idle_scale_to_zero_minutes?: number;
    embedder_runtime?: string;
    agent_resources?: Partial<AgentResourcesSettings>;
  }>("/admin/settings", token, changes);
  return {
    idleMinutes: res.idle_scale_to_zero_minutes ?? current.idleMinutes,
    embedderRuntime:
      res.embedder_runtime !== undefined
        ? normalizeEmbedderRuntime(res.embedder_runtime)
        : current.embedderRuntime,
    agentResources:
      res.agent_resources !== undefined
        ? normalizeAgentResources({ ...current.agentResources, ...res.agent_resources })
        : current.agentResources,
  };
}

// --- S-351: gateway convergence ---------------------------------------
// Two admin POST endpoints that already existed in the control plane
// without any UI. Both are idempotent and safe to re-run after partial
// failures; the endpoints are also the documented repair path for the
// cascade key-convergence warnings in lib/aimodels.ts.

// GatewayKeysResult mirrors the control-plane summary map: per-action
// counts over every agent, plus per-agent failures only when errors > 0.
export type GatewayKeysResult = {
  checked?: number;
  provisioned?: number;
  updated?: number;
  revoked?: number;
  adopted?: number;
  none?: number;
  errors?: number;
  failures?: { agent_id?: string; error?: string }[];
};

// GatewayModelsResult mirrors gatewayModelReconcileReport: which models
// were registered/re-keyed, which failed, stale duplicate deployments of
// an active model's name that were removed (S-437), and gateway
// deployments with no matching ACTIVE model (extras — reported, never
// auto-deleted).
export type GatewayModelsResult = {
  registered?: string[];
  already_present?: string[];
  rekeyed?: string[];
  failed?: { model?: string; error?: string }[];
  removed?: { model_name?: string; deployment_id?: string }[];
  extras?: { model_name?: string; deployment_id?: string }[];
};

export async function reconcileGatewayKeys(token: string): Promise<GatewayKeysResult> {
  return apiPost<GatewayKeysResult>("/admin/gateway/keys/reconcile", token, {});
}

export async function reconcileGatewayModels(token: string): Promise<GatewayModelsResult> {
  return apiPost<GatewayModelsResult>("/admin/gateway/models/reconcile", token, {});
}

// formatFailureList renders up to `max` "who: error" entries and a
// (+N more) tail so a long failure list cannot flood the note line.
function formatFailureList(items: { who: string; error: string }[], max = 3): string {
  const shown = items.slice(0, max).map((f) => `${f.who}: ${f.error}`);
  const more = items.length > max ? ` (+${items.length - max} more)` : "";
  return `${items.length} failure(s): ${shown.join("; ")}${more}`;
}

export function formatGatewayKeysResult(r: GatewayKeysResult): string {
  const parts = [
    `${r.provisioned ?? 0} provisioned`,
    `${r.updated ?? 0} updated`,
    `${r.revoked ?? 0} revoked`,
    `${r.adopted ?? 0} adopted`,
    `${r.none ?? 0} unchanged`,
  ];
  let text = `Gateway keys: checked ${r.checked ?? 0} agent(s) — ${parts.join(", ")}.`;
  const failures = Array.isArray(r.failures) ? r.failures : [];
  if (failures.length > 0) {
    text += ` ${formatFailureList(
      failures.map((f) => ({ who: f.agent_id ?? "unknown agent", error: f.error ?? "unknown error" })),
    )}`;
  }
  return text;
}

export function formatGatewayModelsResult(r: GatewayModelsResult): string {
  const registered = Array.isArray(r.registered) ? r.registered : [];
  const rekeyed = Array.isArray(r.rekeyed) ? r.rekeyed : [];
  const already = Array.isArray(r.already_present) ? r.already_present : [];
  const failed = Array.isArray(r.failed) ? r.failed : [];
  const removed = Array.isArray(r.removed) ? r.removed : [];
  const extras = Array.isArray(r.extras) ? r.extras : [];
  let text =
    `Gateway models: ${registered.length} registered, ${rekeyed.length} re-keyed, ` +
    `${already.length} already present.`;
  if (removed.length > 0) {
    text += ` Removed ${removed.length} stale gateway deployment(s): ${removed
      .map((e) => e.model_name ?? e.deployment_id ?? "unknown")
      .join(", ")}.`;
  }
  if (failed.length > 0) {
    text += ` ${formatFailureList(
      failed.map((f) => ({ who: f.model ?? "unknown model", error: f.error ?? "unknown error" })),
    )}`;
  }
  if (extras.length > 0) {
    text += ` ${extras.length} extra gateway deployment(s) left as-is: ${extras
      .map((e) => e.model_name ?? e.deployment_id ?? "unknown")
      .join(", ")}.`;
  }
  return text;
}
