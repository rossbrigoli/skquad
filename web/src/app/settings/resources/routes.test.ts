// S-204 follow-up: route-level source locks.
//
// Ross's bounce reported (1) breadcrumb links /settings/resources and
// /settings/resources/tools 404 and (2) no reliable way back from a
// tool config page. These locks keep the real routes and the real
// back-link in place (node env, no DOM — same style as the settings
// tab locks).
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const layoutSource = readFileSync(new URL("../../layout.tsx", import.meta.url), "utf8");
const indexSource = readFileSync(new URL("./page.tsx", import.meta.url), "utf8");
const toolsSource = readFileSync(new URL("./tools/page.tsx", import.meta.url), "utf8");
const configSource = readFileSync(
  new URL("./tools/[toolId]/page.tsx", import.meta.url),
  "utf8",
);
const categorySource = readFileSync(
  new URL("./[resourceType]/page.tsx", import.meta.url),
  "utf8",
);
const mcpListSource = readFileSync(new URL("./mcp/page.tsx", import.meta.url), "utf8");
const mcpDetailSource = readFileSync(
  new URL("./mcp/[resourceId]/page.tsx", import.meta.url),
  "utf8",
);

describe("Resources page (S-401: one page)", () => {
  it("renders every type as a section from the shared catalog", () => {
    expect(indexSource).toContain("RESOURCE_SECTIONS");
  });

  it("uses the shared authenticated shell without mounting a second sidebar", () => {
    expect(layoutSource).toContain("<AuthGate>");
    expect(layoutSource).toContain("<AppShell>");
    expect(indexSource).not.toContain("<AppShell");
  });
});

describe("Tools tiles page (S-204 follow-up)", () => {
  it("renders the unified ToolsPanel on the canonical route", () => {
    expect(toolsSource).toContain("<ToolsPanel isAdmin={isAdmin} />");
    expect(toolsSource).toContain("ResourceModal");
  });
});

describe("Tool config page back-link (S-204 follow-up)", () => {
  it("uses a real Link to the Tools tiles page, not history.back()", () => {
    expect(configSource).toContain('href="/settings/resources/tools"');
    expect(configSource).toContain("Back to Tools");
    expect(configSource).not.toContain("window.history.back()");
  });

  it("returns to the Tools tiles page after delete", () => {
    expect(configSource).toContain('router.push("/settings/resources/tools")');
  });
});

describe("Resource category routes (S-401)", () => {
  it("send old per-type links to the type's section and 404 unknown types", () => {
    expect(categorySource).toContain("findResourceSection");
    expect(categorySource).toContain("router.replace(resourceSectionHref(section.key))");
    expect(categorySource).toContain("notFound()");
  });
});

describe("MCP server routes (S-352)", () => {
  it("lists MCP servers on the canonical static route", () => {
    expect(mcpListSource).toContain("<McpResourcePanel");
  });

  it("renders the approval panel from the mcp registry GET", () => {
    expect(mcpDetailSource).toContain("/registry/mcp/");
    expect(mcpDetailSource).toContain("<McpToolsPanel");
    expect(mcpDetailSource).toContain('href="/settings/resources/mcp"');
  });
});
