"use client";

// S-352 (UI-5): MCP servers registry list. MCP resources were long an
// API-only surface (TG-5 registration lives in the control-plane);
// this panel gives them a home under Settings > Resources so the
// per-resource detail page (enumerated tools + approval) is reachable.

import Link from "next/link";
import type { RegistryResource } from "../lib/api";
import { useApi } from "../lib/useApi";
import { EmptyState } from "./EmptyState";
import { StatusChip } from "./StatusChip";
import type { StatusKey } from "../lib/status";

function lifecycleStatusChip(status: string): StatusKey {
  if (status === "active") return "idle";
  if (status === "deprecated") return "paused";
  return "error";
}

export function mcpUpstreamUrl(resource: RegistryResource): string {
  const cfg = resource.endpoint_config;
  if (cfg && typeof cfg === "object" && !Array.isArray(cfg)) {
    const o = cfg as Record<string, unknown>;
    const url = typeof o.url === "string" ? o.url : typeof o.base_url === "string" ? o.base_url : "";
    if (url.trim() !== "") return url;
  }
  return resource.endpoint ?? "—";
}

export function McpResourcePanel() {
  const resources = useApi<RegistryResource[]>("/registry/mcp", 60000);
  const items = resources.data || [];

  return (
    <section>
      <div className="section-head">
        <h2>MCP servers</h2>
      </div>
      {resources.error ? <div className="notice error">{resources.error}</div> : null}
      {items.length === 0 && !resources.loading ? (
        <EmptyState
          title="No MCP servers registered"
          hint="MCP servers are registered through the control-plane API (registry type 'mcp'); their enumerated tools are approved on each server's detail page."
        />
      ) : (
        <div className="entity-list">
          {items.map((r) => {
            const pending =
              r.drift && typeof r.drift === "object" && Array.isArray((r.drift as { pending?: unknown }).pending)
                ? ((r.drift as { pending: unknown[] }).pending.length)
                : 0;
            return (
              <div key={r.id} className="entity-row">
                <div className="entity-main">
                  <Link href={`/settings/resources/mcp/${r.id}`} className="entity-title">
                    {r.name}
                  </Link>
                  <span className="entity-meta mono">upstream: {mcpUpstreamUrl(r)}</span>
                  {r.description ? <span className="entity-meta">{r.description}</span> : null}
                </div>
                <div className="entity-side">
                  {pending > 0 ? (
                    <span className="chip chip-in-review">{pending} pending review</span>
                  ) : null}
                  <StatusChip status={lifecycleStatusChip(r.status)} />
                  <Link href={`/settings/resources/mcp/${r.id}`} className="btn btn-sm">
                    Tools
                  </Link>
                </div>
              </div>
            );
          })}
        </div>
      )}
    </section>
  );
}
