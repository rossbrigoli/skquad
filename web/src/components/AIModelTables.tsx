"use client";

// S-401 — Settings → AI models: the provider list (health and probe
// latency) and one model table per provider. Presentational only; the
// Settings page owns the data, the modals and the actions.

import type { ReactNode } from "react";
import type { AIProvider } from "../lib/api";
import {
  agentCount,
  formatPerMillion,
  formatTokens,
  latencyLabel,
  providerHost,
  providerKindLabel,
  supportsLabel,
  usedByLabel,
  type AIModelWithUsage,
  type ProviderHealth,
} from "../lib/modelLandscape";
import { TEST_REASON_LABELS } from "../lib/providerTest";

function HealthCell({
  health,
}: {
  readonly health: ProviderHealth | undefined;
}) {
  if (!health || health.state === "skipped")
    return <span className="health health-unknown">Not checked</span>;
  if (health.state === "checking")
    return <span className="health health-checking">Checking…</span>;
  if (health.state === "ok") {
    return (
      <span className="health health-ok">
        <span className="health-dot" aria-hidden="true" />
        Healthy
      </span>
    );
  }
  return (
    <span className="health health-bad" title={health.detail || undefined}>
      <span className="health-dot" aria-hidden="true" />
      {TEST_REASON_LABELS[health.reason] ?? "Unhealthy"}
    </span>
  );
}

function latencyOf(health: ProviderHealth | undefined): string {
  if (!health || (health.state !== "ok" && health.state !== "bad")) return "—";
  return latencyLabel(health.latencyMs);
}

export function ProviderHealthTable({
  providers,
  modelCounts,
  health,
  swatches,
  actions,
  showModels = true,
}: {
  readonly providers: AIProvider[];
  readonly modelCounts: Map<string, number>;
  readonly showModels?: boolean;
  readonly health: Record<string, ProviderHealth> | null;
  readonly swatches?: Map<string, string>;
  readonly actions?: (p: AIProvider) => ReactNode;
}) {
  return (
    <table className="data-table provider-table">
      <thead>
        <tr>
          <th scope="col">Provider</th>
          <th scope="col">API</th>
          {showModels ? (
            <th scope="col" className="num">
              Models
            </th>
          ) : null}
          {health ? <th scope="col">Health</th> : null}
          {health ? (
            <th scope="col" className="num">
              Latency
            </th>
          ) : null}
          <th scope="col">Status</th>
          {actions ? (
            <th scope="col">
              <span className="sr-only">Actions</span>
            </th>
          ) : null}
        </tr>
      </thead>
      <tbody>
        {providers.map((p) => (
          <tr key={p.id}>
            <th scope="row">
              <span className="provider-name">
                {swatches?.get(p.id) ? (
                  <span
                    className="chart-swatch"
                    style={{ background: swatches.get(p.id) }}
                    aria-hidden="true"
                  />
                ) : null}
                {p.name}
              </span>
              <span className="provider-host" title={p.base_url}>
                {providerHost(p.base_url)}
              </span>
            </th>
            <td>{providerKindLabel(p.kind)}</td>
            {showModels ? (
              <td className="num">{modelCounts.get(p.id) ?? 0}</td>
            ) : null}
            {health ? (
              <td>
                <HealthCell health={health[p.id]} />
              </td>
            ) : null}
            {health ? <td className="num">{latencyOf(health[p.id])}</td> : null}
            <td>
              {p.status === "active"
                ? "Active"
                : p.status === "deprecated"
                  ? "Deprecated"
                  : p.status}
            </td>
            {actions ? <td className="row-actions">{actions(p)}</td> : null}
          </tr>
        ))}
      </tbody>
    </table>
  );
}

export function ModelTable({
  models,
  maxContext,
  actions,
}: {
  readonly models: AIModelWithUsage[];
  readonly maxContext: number;
  readonly actions?: (m: AIModelWithUsage) => ReactNode;
}) {
  return (
    <div className="table-scroll">
      <table className="data-table model-table">
        <thead>
          <tr>
            <th scope="col">Model</th>
            <th scope="col">Context window</th>
            <th scope="col" className="num">
              Input / 1M
            </th>
            <th scope="col" className="num">
              Output / 1M
            </th>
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
            const share =
              maxContext > 0 && m.context_window > 0
                ? m.context_window / maxContext
                : 0;
            const supports = supportsLabel(m);
            const count = agentCount(m.used_by);
            return (
              <tr
                key={m.id}
                className={m.status === "deprecated" ? "is-muted" : undefined}
              >
                <th scope="row">
                  <span className="model-name">
                    {name}
                    {m.status === "deprecated" ? (
                      <span className="tag">Deprecated</span>
                    ) : null}
                  </span>
                  {m.display_name && m.display_name !== m.model_name ? (
                    <span className="model-id">{m.model_name}</span>
                  ) : null}
                </th>
                <td>
                  <span className="context-cell">
                    <span className="context-bar" aria-hidden="true">
                      <span
                        style={{
                          width: `${Math.max(share * 100, share > 0 ? 2 : 0)}%`,
                        }}
                      />
                    </span>
                    <span className="context-value">
                      {formatTokens(m.context_window)}
                    </span>
                  </span>
                </td>
                <td className="num">
                  {formatPerMillion(m.pricing?.input_per_1m)}
                </td>
                <td className="num">
                  {formatPerMillion(m.pricing?.output_per_1m)}
                </td>
                <td>
                  {supports.length === 0 ? (
                    <span className="muted">Text only</span>
                  ) : (
                    <span className="tag-list">
                      {supports.map((s) => (
                        <span key={s} className="tag">
                          {s}
                        </span>
                      ))}
                    </span>
                  )}
                </td>
                <td
                  title={
                    m.used_by && m.used_by.length > 2
                      ? m.used_by.map((b) => b.agent_name).join(", ")
                      : undefined
                  }
                >
                  {m.used_by ? (
                    <span className={count === 0 ? "muted" : undefined}>
                      {usedByLabel(m.used_by)}
                    </span>
                  ) : (
                    "—"
                  )}
                </td>
                {actions ? <td className="row-actions">{actions(m)}</td> : null}
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
