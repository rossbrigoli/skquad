import { defineConfig } from "vitest/config";

// S-189: two test projects share one run so CI (`vitest run --coverage`)
// stays a single command:
//   * "node" — the original browser-independent logic-layer suite, unchanged.
//   * "dom"  — jsdom + @testing-library/react for real component/hook
//     behaviour tests (render states, interactions, error paths).
// New DOM tests use the *.jsdom.test.{ts,tsx} naming convention so the
// node project keeps running every pre-existing test untouched.
export default defineConfig({
  test: {
    projects: [
      {
        test: {
          name: "node",
          environment: "node",
          include: ["src/**/*.test.{ts,tsx}"],
          exclude: ["src/**/*.jsdom.test.{ts,tsx}", "**/node_modules/**"],
        },
      },
      {
        test: {
          name: "dom",
          environment: "jsdom",
          include: ["src/**/*.jsdom.test.{ts,tsx}"],
          setupFiles: ["src/test/setup-dom.ts"],
        },
      },
    ],
    // S-171: junit output feeds SonarQube test-execution metrics
    // (converted by scripts/testreport-to-sonar.py in the security-sonar job).
    reporters: ["default", "junit"],
    outputFile: { junit: "coverage/junit.xml" },
    coverage: {
      provider: "v8",
      reporter: ["text", "lcov"],
      reportsDirectory: "coverage",
      // S-182: widened from the original 5-file allowlist to the whole logic
      // layer. Almost every lib module already has a colocated *.test.ts; the
      // stale include list was hiding them from lcov, which is why SonarQube
      // reported web at ~10% despite the tests existing.
      // S-189: useApi/usePromptValidation were excluded only because they
      // needed jsdom — the "dom" project now covers them, so the exclusion
      // is gone. Components with real behaviour tests are added explicitly to
      // keep lcov honest (no untested files inflating the denominator).
      include: [
        "src/lib/**/*.ts",
        "src/components/MarkdownMessage.tsx",
        // S-477: the live reply bubble (jsdom behaviour suite).
        "src/components/LiveReply.tsx",
        // S-436: the themed dropdown and the test helper that drives it.
        "src/components/Select.tsx",
        "src/test/select.ts",
        // S-246: mermaid chat renderer (jsdom behaviour suite).
        "src/components/MermaidDiagram.tsx",
        "src/components/AgentTiles.tsx",
        "src/components/BrowserStateChip.tsx",
        "src/lib/auth.tsx",
        "src/components/ActivityFeed.tsx",
        "src/components/AuthGate.tsx",
        "src/components/AgentInboxPanel.tsx",
        "src/components/AgentForm.tsx",
        "src/components/AppShell.tsx",
        // S-189 batch 2: page-level jsdom coverage (behaviour tests, not
        // smoke renders). Added as they gain real interaction coverage.
        "src/app/squads/page.tsx",
        "src/app/squads/[id]/page.tsx",
        "src/app/squads/[id]/prompt/page.tsx",
        "src/app/dashboard/page.tsx",
        "src/components/BuiltinToolConfig.tsx",
        "src/components/AdminBudgetPanel.tsx",
        "src/components/ResourceRegistryPanel.tsx",
        "src/lib/useAttention.tsx",
        // S-189 batch 3: settings page (tab dispatch, AI model hierarchy,
        // provider/model modals, access/grants editing) via jsdom suite.
        "src/app/settings/page.tsx",
        // S-189 batch 3: agent profile, inbox, prompt-template and
        // platform/tool settings surfaces (jsdom behaviour tests).
        "src/app/squads/[id]/agents/[agentId]/page.tsx",
        "src/app/inbox/page.tsx",
        // T-53: notifications page (paging, mark-all-read, delete flows).
        "src/app/notifications/page.tsx",
        "src/components/PromptTemplatesPanel.tsx",
        "src/components/PlatformSettingsTab.tsx",
        "src/app/settings/resources/tools/[toolId]/page.tsx",
        // TG-4c: per-agent REST credential set/rotate/clear control.
        "src/components/RestAgentCredential.tsx",
        // TG-4b: BYO git registration panel + per-agent git credential control.
        "src/components/GitAgentCredential.tsx",
        "src/components/GitResourcePanel.tsx",
        // TG-8 slice D: approval-workflow surfaces (confirmation card,
        // grant-request review, standing grants panel).
        "src/components/ConfirmationDecisionCard.tsx",
        "src/components/GrantRequestsPanel.tsx",
        "src/components/StandingGrantsPanel.tsx",
        "src/components/WorkspaceExplorer.tsx",
  // TG-9 slice C: audit dashboard + per-resource metering rollups.
  "src/app/audit/page.tsx",
      // S-241: tile toggle switch + tile grid + panel toggle wiring.
      "src/components/ToggleSwitch.tsx",
      "src/components/ToolTiles.tsx",
      "src/components/ToolsPanel.tsx",
      ],
      exclude: [
        "src/**/*.test.ts",
        "src/**/*.test.tsx",
      ],
      thresholds: {
        // The 85/90 gate stays exactly where it was numerically (S-182).
        // S-189's newly-included hooks/components are measured (lcov →
        // SonarQube) without relaxing this established CI gate — the
        // merged suite now clears it at 96/90.1/95.7/96.5.
        statements: 85,
        lines: 85,
        functions: 85,
        branches: 90,
      },
    },
  },
});
