// S-401 — Settings → Resources as one page. One section per resource
// type with an in-page index and counts. The section catalog and the
// one-line row summaries live here so they are testable without a DOM.

import type { RegistryResource } from "./api";
import { gitCeilingSummary, type GitCeiling } from "./gitResources";
import { restCeilingSummary, type RestCeiling } from "./restResources";
import { sshCeilingSummary, type SshCeiling } from "./sshResources";

// How a section adds and edits entries: a purpose-built modal (REST,
// git, ssh), the generic registry modal, or not at all (MCP servers are
// registered through the API; tools are configured on their own page).
export type ResourceEditor = "rest" | "git" | "ssh" | "generic" | "none";

export type ResourceSection = {
  readonly key: string;
  readonly id: string;
  readonly label: string;
  // noun is the label inside a sentence ("No SSH hosts registered yet.").
  readonly noun: string;
  readonly hint: string;
  readonly addLabel: string;
  readonly editor: ResourceEditor;
};

// RESOURCE_SECTIONS is the page order.
export const RESOURCE_SECTIONS: readonly ResourceSection[] = [
  {
    key: "tools",
    id: "res-tools",
    label: "Tools",
    noun: "tools",
    hint: "Built-in tools and registered tools. Open a tool to configure it.",
    addLabel: "Add tool",
    editor: "generic",
  },
  {
    key: "apis",
    id: "res-apis",
    label: "APIs",
    noun: "APIs",
    hint: "External REST APIs with write-only credentials and a policy ceiling.",
    addLabel: "Add API",
    editor: "rest",
  },
  {
    key: "mcp",
    id: "res-mcp",
    label: "MCP servers",
    noun: "MCP servers",
    hint: "Approve each server's tools before agents can call them.",
    addLabel: "",
    editor: "none",
  },
  {
    key: "git",
    id: "res-git",
    label: "Git repos",
    noun: "git repos",
    hint: "Git hosts with repo-scoped, credential-governed access.",
    addLabel: "Add git host",
    editor: "git",
  },
  {
    key: "ssh",
    id: "res-ssh",
    label: "SSH hosts",
    noun: "SSH hosts",
    hint: "Governed ssh access through the terminal service.",
    addLabel: "Add SSH host",
    editor: "ssh",
  },
  {
    key: "knowledge-bases",
    id: "res-knowledge-bases",
    label: "Knowledge bases",
    noun: "knowledge bases",
    hint: "Curated knowledge agents can search.",
    addLabel: "Add knowledge base",
    editor: "generic",
  },
  {
    key: "skills",
    id: "res-skills",
    label: "Skills",
    noun: "skills",
    hint: "Reusable capabilities agents can install.",
    addLabel: "Add skill",
    editor: "generic",
  },
  {
    key: "project-workspaces",
    id: "res-project-workspaces",
    label: "Project workspaces",
    noun: "project workspaces",
    hint: "Workspace resources scoped to projects.",
    addLabel: "Add project workspace",
    editor: "generic",
  },
];

export function findResourceSection(key: string | undefined): ResourceSection | undefined {
  if (!key) return undefined;
  return RESOURCE_SECTIONS.find((s) => s.key === key);
}

// resourceSectionHref is the anchor of a type's section on the one page.
export function resourceSectionHref(key: string): string {
  const section = findResourceSection(key);
  return section ? `/settings/resources#${section.id}` : "/settings/resources";
}

// emptyLine is the one-line empty state of a section.
export function emptyLine(section: ResourceSection, isAdmin: boolean): string {
  const none = `No ${section.noun} registered yet.`;
  if (section.key === "mcp") return `${none} MCP servers are registered through the control-plane API.`;
  if (!isAdmin) return none;
  return `${none} Use ${section.addLabel} to register one.`;
}

export function asObject(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value) ? (value as Record<string, unknown>) : {};
}

function host(url: unknown): string {
  if (typeof url !== "string" || url.trim() === "") return "";
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

// mcpUpstreamUrl is the MCP server's upstream URL from its endpoint
// config, falling back to the registry endpoint.
export function mcpUpstreamUrl(resource: RegistryResource): string {
  const o = asObject(resource.endpoint_config);
  const url = typeof o.url === "string" ? o.url : typeof o.base_url === "string" ? o.base_url : "";
  if (url.trim() !== "") return url;
  return resource.endpoint ?? "—";
}

// mcpPendingCount is the number of enumerated MCP tools awaiting review.
export function mcpPendingCount(resource: RegistryResource): number {
  const drift = asObject(resource.drift);
  return Array.isArray(drift.pending) ? drift.pending.length : 0;
}

// resourceSummary is the one-line detail under a resource's name: where
// it points and what its ceiling allows.
export function resourceSummary(key: string, r: RegistryResource): string {
  const cfg = asObject(r.endpoint_config);
  switch (key) {
    case "apis": {
      const parts = [host(cfg.base_url), restCeilingSummary(asObject(r.policy_ceiling) as RestCeiling)];
      return parts.filter(Boolean).join(" · ");
    }
    case "git": {
      const parts = [host(cfg.base_url), gitCeilingSummary(asObject(r.policy_ceiling) as GitCeiling)];
      return parts.filter(Boolean).join(" · ");
    }
    case "ssh": {
      const user = typeof cfg.ssh_user === "string" && cfg.ssh_user !== "" ? `user ${cfg.ssh_user}` : "";
      const port = `port ${typeof cfg.port === "number" ? cfg.port : 22}`;
      const auth = cfg.auth_mode === "static_key" ? "static key" : "CA certificates";
      return [user, port, auth, sshCeilingSummary(asObject(r.policy_ceiling) as SshCeiling)].filter(Boolean).join(" · ");
    }
    case "mcp":
      return mcpUpstreamUrl(r);
    default:
      return r.description || r.endpoint || "";
  }
}

// statusLabel names a registry lifecycle status.
export function statusLabel(status: string): string {
  if (status === "active") return "Active";
  if (status === "deprecated") return "Deprecated";
  if (status === "") return "Unknown";
  return status.charAt(0).toUpperCase() + status.slice(1);
}
