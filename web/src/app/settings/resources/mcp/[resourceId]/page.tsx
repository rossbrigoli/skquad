"use client";

// S-352 (UI-5): MCP resource detail page.
//
// /settings/resources/mcp/{id} — the surface where an admin reviews
// the gateway-enumerated tools of one MCP server and approves them.
// The resource row (GET /registry/mcp/{id}) carries everything the
// section needs: tools_snapshot, policy_ceiling.tools_allow and the
// computed drift view. Re-enumerate/approve are platform-admin routes
// server-side; non-admins get the read-only state view.

import Link from "next/link";
import { useParams } from "next/navigation";
import { AppShell } from "../../../../../components/AppShell";
import { AuthGate } from "../../../../../components/AuthGate";
import { EmptyState } from "../../../../../components/EmptyState";
import { McpToolsPanel } from "../../../../../components/McpToolsPanel";
import { StatusChip } from "../../../../../components/StatusChip";
import { useApi } from "../../../../../lib/useApi";
import { useAuth } from "../../../../../lib/auth";
import { isPlatformAdmin } from "../../../../../lib/aimodels";
import type { RegistryResource } from "../../../../../lib/api";
import { mcpUpstreamUrl } from "../../../../../components/McpResourcePanel";

export default function McpResourcePage() {
  const params = useParams<{ resourceId: string }>();
  const resourceId = Array.isArray(params?.resourceId) ? params.resourceId[0] : params?.resourceId ?? "";
  const { user } = useAuth();
  const isAdmin = isPlatformAdmin(user?.role);
  const resource = useApi<RegistryResource>(`/registry/mcp/${encodeURIComponent(resourceId)}`, 0);

  return (
    <AuthGate>
      <AppShell>
        <section>
          <Link href="/settings/resources/mcp" className="btn btn-sm">
            ← Back to MCP servers
          </Link>
          {resource.error ? (
            <EmptyState
              title="MCP server not found"
              hint={resource.error || "This MCP resource does not exist (or you cannot access it)."}
            />
          ) : null}
          {resource.loading && !resource.data ? <div className="notice">Loading MCP server…</div> : null}
          {resource.data ? (
            <>
              <div className="section-head" style={{ marginTop: "var(--space-3)" }}>
                <h1 className="page-title">{resource.data.name}</h1>
                <span className="entity-side">
                  <StatusChip status={resource.data.status === "active" ? "idle" : "error"} />
                </span>
              </div>
              {resource.data.description ? (
                <p className="entity-meta">{resource.data.description}</p>
              ) : null}
              <p className="entity-meta mono">upstream: {mcpUpstreamUrl(resource.data)}</p>
              <McpToolsPanel
                resource={resource.data}
                isAdmin={isAdmin}
                onChanged={() => resource.refresh()}
              />
            </>
          ) : null}
        </section>
      </AppShell>
    </AuthGate>
  );
}
