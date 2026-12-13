// S-401: the one-page Resources catalog and row summaries.
import { describe, expect, it } from "vitest";
import type { RegistryResource } from "./api";
import {
  billingLabel,
  detailColumn,
  detailValue,
  emptyLine,
  grantedLabel,
  matchesQuery,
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
  it("is one line with the section hint", () => {
    const ssh = findResourceSection("ssh")!;
    expect(emptyLine(ssh)).toBe("None yet. Governed shell access through the terminal service.");
    expect(emptyLine(findResourceSection("mcp")!)).toBe(
      "None yet. Review each server's tools, then approve the ones agents may call.",
    );
  });
});

describe("table columns", () => {
  it("labels and fills the detail column per type", () => {
    expect(detailColumn("apis")).toBe("Base URL");
    expect(detailValue("apis", res({ endpoint_config: { base_url: "https://api.github.com/v3" } }))).toBe("api.github.com");
    expect(detailColumn("git")).toBe("Repositories");
    expect(detailValue("git", res({ policy_ceiling: { repos_allow: ["o/a", "o/b"] } }))).toBe("o/a, o/b");
    expect(detailValue("git", res({ endpoint_config: { base_url: "https://github.com" } }))).toBe("github.com");
    expect(detailValue("ssh", res({ policy_ceiling: { hosts_allow: ["db-1"] } }))).toBe("db-1");
    expect(detailValue("ssh", res({}))).toBe("—");
    expect(detailColumn("skills")).toBe("Description");
    expect(detailValue("skills", res({ description: "Writes docs" }))).toBe("Writes docs");
  });

  it("renders grant counts and billing", () => {
    expect(grantedLabel(undefined)).toBe("—");
    expect(grantedLabel(0)).toBe("No agents");
    expect(grantedLabel(1)).toBe("1 agent");
    expect(grantedLabel(5)).toBe("5 agents");
    expect(billingLabel(res({}))).toBe("Not metered");
    expect(billingLabel(res({ metered: true, price_per_call: 0.02 }))).toBe("$0.02 / call");
    expect(billingLabel(res({ metered: true, price_per_call: 0.005 }))).toBe("$0.0050 / call");
    expect(billingLabel(res({ metered: true, price_per_call: 0 }))).toBe("Free");
  });

  it("filters on any field, ignoring case", () => {
    expect(matchesQuery("", "x")).toBe(true);
    expect(matchesQuery("GIT", "Repo", "github.com")).toBe(true);
    expect(matchesQuery("nope", "Repo", undefined)).toBe(false);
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
