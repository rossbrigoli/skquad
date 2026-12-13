// S-401: the one-page Resources catalog and row summaries.
import { describe, expect, it } from "vitest";
import type { RegistryResource } from "./api";
import {
  emptyLine,
  findResourceSection,
  mcpPendingCount,
  mcpUpstreamUrl,
  RESOURCE_SECTIONS,
  resourceSectionHref,
  resourceSummary,
  statusLabel,
} from "./resourceSections";

function res(over: Partial<RegistryResource>): RegistryResource {
  return { id: "r1", type: "apis", name: "res", status: "active", ...over } as RegistryResource;
}

describe("RESOURCE_SECTIONS", () => {
  it("lists the types in page order with unique anchors", () => {
    expect(RESOURCE_SECTIONS.map((s) => s.label)).toEqual([
      "Tools",
      "APIs",
      "MCP servers",
      "Git repos",
      "SSH hosts",
      "Knowledge bases",
      "Skills",
      "Project workspaces",
    ]);
    expect(new Set(RESOURCE_SECTIONS.map((s) => s.id)).size).toBe(RESOURCE_SECTIONS.length);
  });

  it("maps old category keys to section anchors", () => {
    expect(resourceSectionHref("ssh")).toBe("/settings/resources#res-ssh");
    expect(resourceSectionHref("knowledge-bases")).toBe("/settings/resources#res-knowledge-bases");
    expect(resourceSectionHref("nope")).toBe("/settings/resources");
    expect(findResourceSection(undefined)).toBeUndefined();
  });
});

describe("emptyLine", () => {
  it("says what to do, keeping acronyms", () => {
    const ssh = findResourceSection("ssh")!;
    expect(emptyLine(ssh, true)).toBe("No SSH hosts registered yet. Use Add SSH host to register one.");
    expect(emptyLine(ssh, false)).toBe("No SSH hosts registered yet.");
    expect(emptyLine(findResourceSection("mcp")!, true)).toBe(
      "No MCP servers registered yet. MCP servers are registered through the control-plane API.",
    );
  });
});

describe("resourceSummary", () => {
  it("summarises APIs by host and ceiling", () => {
    const r = res({
      endpoint_config: { base_url: "https://api.github.com", auth_kind: "bearer" },
      policy_ceiling: { methods: ["GET"], path_allow: ["/repos/**"] },
    });
    expect(resourceSummary("apis", r)).toMatch(/^api\.github\.com · methods: GET · allow: \/repos\/\*\*/);
  });

  it("summarises git and ssh resources", () => {
    expect(
      resourceSummary("git", res({ endpoint_config: { base_url: "https://github.com" }, policy_ceiling: { repos_allow: ["o/r"] } })),
    ).toMatch(/^github\.com · repos: o\/r · push: read-only/);
    expect(resourceSummary("ssh", res({ endpoint_config: { ssh_user: "ops", auth_mode: "static_key" } }))).toMatch(
      /^user ops · port 22 · static key · hosts: none/,
    );
  });

  it("uses the upstream for MCP servers and the description otherwise", () => {
    expect(resourceSummary("mcp", res({ endpoint_config: { url: "http://mcp:8081" } }))).toBe("http://mcp:8081");
    expect(mcpUpstreamUrl(res({ endpoint: "http://fallback" }))).toBe("http://fallback");
    expect(mcpUpstreamUrl(res({}))).toBe("—");
    expect(resourceSummary("skills", res({ description: "Writes docs" }))).toBe("Writes docs");
    expect(resourceSummary("skills", res({}))).toBe("");
  });

  it("counts MCP tools awaiting review", () => {
    expect(mcpPendingCount(res({ drift: { pending: ["a", "b"] } }))).toBe(2);
    expect(mcpPendingCount(res({ drift: null }))).toBe(0);
  });
});

describe("statusLabel", () => {
  it("names lifecycle states", () => {
    expect(statusLabel("active")).toBe("Active");
    expect(statusLabel("deprecated")).toBe("Deprecated");
    expect(statusLabel("retired")).toBe("Retired");
    expect(statusLabel("")).toBe("Unknown");
  });
});
