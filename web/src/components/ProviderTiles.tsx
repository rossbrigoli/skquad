"use client";

// S-230: AI providers on the dashboard, with liveness and the provider's
// aggregated last-30-days cost across all of its AI models.
// S-416: one-line cards as on the Dashboard board: a status dot, the
// provider's name, and on the right its probe latency and cost. The dot
// is never the only signal: offline and inactive providers say so in
// words, and the card's accessible name carries the state.
// S-429: the state is the credential check, so a provider that answers
// but refuses its key says "Auth failed", as Settings > AI Models does.

import { providerChip, providerStateLabel, type DashboardProvider } from "../lib/dashboard";
import type { ProviderUsage } from "../lib/usage";
import { formatCompact, formatMoneyCents } from "../lib/format";

// providerTileClass maps liveness to the card's modifier class. Exported
// so the class contract is unit-testable without rendering.
export function providerTileClass(online: boolean): string {
  const parts = ["provider-tile"];
  if (online) parts.push("provider-tile--online");
  return parts.join(" ");
}

// providerTileMeta is the right-hand figure line: "294 ms · $388.10" for
// a live provider, the state word in place of the latency otherwise.
export function providerTileMeta(
  provider: DashboardProvider,
  usageRow: ProviderUsage | undefined,
  currency: string,
): string {
  const state = providerStateLabel(provider);
  const cost = formatMoneyCents(usageRow?.cost ?? 0, currency);
  if (state !== "online") return `${state} · ${cost}`;
  return provider.latency_ms ? `${provider.latency_ms} ms · ${cost}` : cost;
}

// providerTileTitle is the hover text: the usage behind the cost, per
// model, and the probe error when there is one.
export function providerTileTitle(provider: DashboardProvider, usageRow: ProviderUsage | undefined, currency: string): string {
  const lines = [`${provider.name} (${provider.kind})`];
  if (usageRow) {
    lines.push(`Last 30 days: ${formatMoneyCents(usageRow.cost, currency)} · ${formatCompact(usageRow.tokens)} tokens`);
    for (const m of usageRow.models ?? []) {
      lines.push(`${m.model}: ${formatMoneyCents(m.cost, currency)} · ${formatCompact(m.tokens)} tokens`);
    }
  } else {
    lines.push("No usage in the last 30 days");
  }
  if (provider.error) lines.push(`Error: ${provider.error}`);
  return lines.join("\n");
}

export function ProviderTile({
  provider,
  usageRow,
  currency,
}: {
  readonly provider: DashboardProvider;
  readonly usageRow: ProviderUsage | undefined;
  readonly currency: string;
}) {
  const chip = providerChip(provider);
  const online = chip.label === "online";
  return (
    <div
      className={providerTileClass(online)}
      aria-label={`${provider.name}, ${providerStateLabel(provider)}`}
      title={providerTileTitle(provider, usageRow, currency)}
    >
      <span className={`provider-tile-dot is-${chip.label}`} aria-hidden="true" />
      <span className="provider-tile-name">{provider.name}</span>
      <span className="provider-tile-meta mono">{providerTileMeta(provider, usageRow, currency)}</span>
    </div>
  );
}

export function ProviderTilesGrid({
  providers,
  usageMap,
  currency,
}: {
  readonly providers: readonly DashboardProvider[];
  readonly usageMap: ReadonlyMap<string, ProviderUsage>;
  readonly currency: string;
}) {
  return (
    <div className="provider-tile-grid">
      {providers.map((provider) => (
        <ProviderTile
          key={provider.id}
          provider={provider}
          usageRow={usageMap.get(provider.id)}
          currency={currency}
        />
      ))}
    </div>
  );
}
