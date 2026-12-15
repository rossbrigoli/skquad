"use client";

// S-401 — Settings → AI models (design canvas "Settings, AI providers and
// models"): provider cards with health and probe latency, and one Models
// card with a sub-header and table per provider. Presentational only; the
// Settings page owns the data, the modals and the actions.

import type { ReactNode } from "react";
import type { AIProvider } from "../lib/api";
import {
  agentCount,
  formatTokens,
  latencyLabel,
  pricePair,
  providerHost,
  providerKindLabel,
  providerSummary,
  supportsLabel,
  usedByLabel,
  type AIModelWithUsage,
  type ProviderHealth,
} from "../lib/modelLandscape";
import { TEST_REASON_LABELS } from "../lib/providerTest";
import { orText } from "../lib/format";
import { Loading } from "./Loading";

function HealthBadge({ health }: { readonly health: ProviderHealth | undefined }) {
  if (!health || health.state === "skipped") return <span className="health health-unknown">Not checked</span>;
  if (health.state === "checking") return <span className="health health-checking"><Loading>Checking…</Loading></span>;
  if (health.state === "ok") {
    return (
      <span className="health health-ok" title="Healthy">
        <span className="health-dot" aria-hidden="true" />
        <span className="sr-only">Healthy, </span>
        {latencyLabel(health.latencyMs)}
      </span>
    );
  }
  return (
    <span className="health health-bad" title={orText(health.detail, undefined)}>
      <span className="health-dot" aria-hidden="true" />
      {TEST_REASON_LABELS[health.reason] ?? "Unhealthy"} · {latencyLabel(health.latencyMs)}
    </span>
  );
}

export function ProviderCard({
  provider,
  models,
  health,
  color,
  actions,
}: {
  readonly provider: AIProvider;
  readonly models: AIModelWithUsage[];
  readonly health?: ProviderHealth;
  readonly color?: string;
  readonly actions?: ReactNode;
}) {
  return (
    <article className="provider-card" aria-label={provider.name}>
      <div className="provider-card-head">
        <span className="provider-swatch" style={color ? { background: color } : undefined} aria-hidden="true" />
        <span className="provider-card-name">{provider.name}</span>
        {provider.status !== "active" ? (
          <span className="tag">{provider.status === "deprecated" ? "Deprecated" : provider.status}</span>
        ) : null}
        {health ? <HealthBadge health={health} /> : null}
      </div>
      <div className="provider-card-meta mono" title={provider.base_url}>
        {providerKindLabel(provider.kind)} · {providerHost(provider.base_url)}
      </div>
      <div className="provider-card-summary">{providerSummary(models)}</div>
      {actions ? <div className="provider-card-actions">{actions}</div> : null}
    </article>
  );
}

function ModelRows({
  models,
  maxContext,
  actions,
}: {
  readonly models: AIModelWithUsage[];
  readonly maxContext: number;
  readonly actions?: (m: AIModelWithUsage) => ReactNode;
}) {
  return (
    <table className="data-table model-table">
      <thead>
        <tr>
          <th scope="col">Model</th>
          <th scope="col">Context window</th>
          <th scope="col">Price per 1M · in / out</th>
          <th scope="col">Supports</th>
          <th scope="col">Used by</th>
          {actions ? (
            <th scope="col">
              <span className="sr-only">Actions</span>
            </th>
          ) : null}
        </tr>
      </thead>
      <tbody>
        {models.map((m) => {
          const name = m.display_name || m.model_name;
          const share = maxContext > 0 && m.context_window > 0 ? m.context_window / maxContext : 0;
          const supports = supportsLabel(m);
          const count = agentCount(m.used_by);
          return (
            <tr key={m.id} className={m.status === "deprecated" ? "is-muted" : undefined}>
              <th scope="row">
                <span className="model-name">
                  {name}
                  {m.status === "deprecated" ? <span className="tag">Deprecated</span> : null}
                </span>
                <span className="model-id">{m.model_name}</span>
              </th>
              <td>
                <span className="context-cell">
                  <span className="context-bar" aria-hidden="true">
                    <span style={{ width: `${Math.max(share * 100, share > 0 ? 2 : 0)}%` }} />
                  </span>
                  <span className="context-value mono">{formatTokens(m.context_window)}</span>
                </span>
              </td>
              <td className="mono price-pair">{pricePair(m)}</td>
              <td className={supports.length === 0 ? "muted" : undefined}>
                {supports.length === 0 ? "Text only" : supports.join(" · ")}
              </td>
              <td
                className={count === 0 || m.used_by?.every((b) => b.slot === "fallback") ? "muted" : undefined}
                title={m.used_by && m.used_by.length > 2 ? m.used_by.map((b) => b.agent_name).join(", ") : undefined}
              >
                {usedByLabel(m.used_by)}
              </td>
              {actions ? <td className="row-actions">{actions(m)}</td> : null}
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

export type ModelGroup = { id: string; name: string; color?: string; models: AIModelWithUsage[] };

// ModelsCard is one card with a sub-header and table per provider. All
// tables share one column grid, so they line up.
export function ModelsCard({
  groups,
  maxContext,
  actions,
}: {
  readonly groups: ModelGroup[];
  readonly maxContext: number;
  readonly actions?: (m: AIModelWithUsage) => ReactNode;
}) {
  return (
    <div className="panel-card models-card">
      <div className="table-scroll">
        {groups.map((g) => (
          <section key={g.id} className="model-group" aria-label={`${g.name} models`}>
            <div className="model-group-head">
              <span className="provider-swatch" style={g.color ? { background: g.color } : undefined} aria-hidden="true" />
              {g.name}
            </div>
            {g.models.length === 0 ? (
              <p className="model-group-empty">No models registered under this provider yet.</p>
            ) : (
              <ModelRows models={g.models} maxContext={maxContext} actions={actions} />
            )}
          </section>
        ))}
      </div>
    </div>
  );
}
