"use client";

// S-352 (UI-5): MCP servers registry list, with the per-resource detail
// page (enumerated tools + approval) one click away. S-416: platform
// admins add a server here with the Add MCP server dialog.

import Link from "next/link";
import { useState } from "react";
import { isPlatformAdmin } from "../lib/aimodels";
import type { RegistryResource } from "../lib/api";
import { useAuth } from "../lib/auth";
import { useApi } from "../lib/useApi";
import { Loading } from "./Loading";
import { EmptyState } from "./EmptyState";
import { McpServerModal } from "./McpServerModal";
import { StatusChip } from "./StatusChip";
import type { StatusKey } from "../lib/status";
import { mcpUpstreamUrl } from "../lib/resourceSections";

function lifecycleStatusChip(status: string): StatusKey {
  if (status === "active") return "idle";
  if (status === "deprecated") return "paused";
  return "error";
}

// S-401: shared with the one-page Resources view.
export { mcpUpstreamUrl };

export function McpResourcePanel() {
  const { user } = useAuth();
  const isAdmin = isPlatformAdmin(user?.role);
  const resources = useApi<RegistryResource[]>("/registry/mcp", 60000);
  const [adding, setAdding] = useState(false);
  const items = resources.data || [];

  return (
    <section>
      <div className="section-head">
        <h2>MCP servers</h2>
        {isAdmin ? (
          <button type="button" className="btn btn-primary" onClick={() => setAdding(true)}>
            Add MCP server
          </button>
        ) : null}
      </div>
      {resources.error ? <div className="notice error">{resources.error}</div> : null}
      {resources.loading && !items.length ? (
        <Loading>Loading MCP servers…</Loading>
      ) : items.length === 0 ? (
        <EmptyState
          title="No MCP servers yet"
          hint="Add a server, then approve the tools agents may call on the server's page."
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
      {adding ? (
        <McpServerModal
          onClose={() => setAdding(false)}
          onSaved={() => {
            setAdding(false);
            resources.refresh();
          }}
        />
      ) : null}
    </section>
  );
}
