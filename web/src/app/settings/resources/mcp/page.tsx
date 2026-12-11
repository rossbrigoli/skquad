"use client";

// S-352 (UI-5): canonical MCP servers route. Static segment, so it
// wins over the generic [resourceType] page (same posture as the
// tools tiles page).

import { AppShell } from "../../../../components/AppShell";
import { AuthGate } from "../../../../components/AuthGate";
import { McpResourcePanel } from "../../../../components/McpResourcePanel";

export default function McpServersPage() {
  return (
    <AuthGate>
      <AppShell>
        <div className="section-head">
          <h1 className="page-title">MCP servers</h1>
        </div>
        <McpResourcePanel />
      </AppShell>
    </AuthGate>
  );
}
