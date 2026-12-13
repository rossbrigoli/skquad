// S-401 — Settings → Resources as one page. One section per resource
// type with an in-page index and counts. The section catalog and the
// one-line row summaries live here so they are testable without a DOM.

import type { RegistryResource } from "./api";
import { firstText } from "./format";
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
    hint: "Built-in and registered tools. Grant them per agent from the agent's Settings tab.",
    addLabel: "Add tool",
    editor: "generic",
  },
  {
    key: "apis",
    id: "res-apis",
    label: "APIs",
    hint: "External REST APIs. Credentials stay in skquad; agents never see them.",
    addLabel: "Add API",
    editor: "rest",
  },
  {
    key: "mcp",
    id: "res-mcp",
    label: "MCP servers",
    hint: "Review each server's tools, then approve the ones agents may call.",
    addLabel: "",
    editor: "none",
  },
  {
    key: "git",
    id: "res-git",
    label: "Git repos",
    hint: "Repo-scoped access through a credential skquad holds.",
    addLabel: "Add repo",
    editor: "git",
  },
  {
    key: "ssh",
    id: "res-ssh",
    label: "SSH hosts",
    hint: "Governed shell access through the terminal service.",
    addLabel: "Add SSH host",
    editor: "ssh",
  },
  {
    key: "knowledge-bases",
    id: "res-knowledge-bases",
    label: "Knowledge bases",
    hint: "Curated sources agents can search.",
    addLabel: "Add knowledge base",
    editor: "generic",
  },
  {
    key: "skills",
    id: "res-skills",
    label: "Skills",
    hint: "Reusable capabilities agents can install.",
    addLabel: "Add skill",
    editor: "generic",
  },
  {
    key: "project-workspaces",
    id: "res-project-workspaces",
    label: "Project workspaces",
    hint: "Workspaces scoped to a project.",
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

// emptyLine is the one-line empty state of a section, shown in the
// compact list of empty types at the end of the page.
export function emptyLine(section: ResourceSection): string {
  if (section.key === "mcp") return "None yet. MCP servers are registered through the control-plane API.";
  return `None yet. ${section.hint}`;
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
  const url = [o.url, o.base_url].find((v): v is string => typeof v === "string") ?? "";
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
      return firstText(r.description, r.endpoint);
  }
}

// statusLabel names a registry lifecycle status.
export function statusLabel(status: string): string {
  if (status === "active") return "Active";
  if (status === "deprecated") return "Deprecated";
  if (status === "") return "Unknown";
  return status.charAt(0).toUpperCase() + status.slice(1);
}

// --- S-401 design pass: table columns, grant counts, filter ---------------

// A registry row as listed with ?include=grants. An older control plane
// omits granted_agents; the UI then shows "—".
export type CountedResource = RegistryResource & { granted_agents?: number };

export const GRANTS_QUERY = "include=grants";

// grantedLabel renders the "Granted to" cell.
export function grantedLabel(n: number | undefined): string {
  if (n === undefined || n === null || !Number.isFinite(n)) return "—";
  if (n === 0) return "No agents";
  return n === 1 ? "1 agent" : `${n} agents`;
}

// billingLabel renders a resource's per-call billing.
export function billingLabel(r: RegistryResource): string {
  if (!r.metered) return "Not metered";
  const price = Number(r.price_per_call ?? 0);
  if (!Number.isFinite(price) || price === 0) return "Free";
  const digits = price < 0.01 ? 4 : 2;
  return `$${price.toFixed(digits)} / call`;
}

function list(v: unknown): string[] {
  return Array.isArray(v) ? v.filter((x): x is string => typeof x === "string" && x.trim() !== "") : [];
}

// detailColumn is the per-type second column: what the resource points at.
export function detailColumn(key: string): string {
  switch (key) {
    case "apis":
      return "Base URL";
    case "git":
      return "Repositories";
    case "ssh":
      return "Hosts";
    case "mcp":
      return "Upstream";
    default:
      return "Description";
  }
}

// detailValue fills detailColumn for one resource.
export function detailValue(key: string, r: RegistryResource): string {
  const cfg = asObject(r.endpoint_config);
  const ceiling = asObject(r.policy_ceiling);
  switch (key) {
    case "apis":
      return firstText(host(cfg.base_url), r.endpoint, "—");
    case "git": {
      const repos = list(ceiling.repos_allow);
      return repos.length > 0 ? repos.join(", ") : firstText(host(cfg.base_url), "—");
    }
    case "ssh": {
      const hosts = list(ceiling.hosts_allow);
      return hosts.length > 0 ? hosts.join(", ") : "—";
    }
    case "mcp":
      return mcpUpstreamUrl(r);
    default:
      return firstText(r.description, r.endpoint, "—");
  }
}

// matchesQuery is the index filter: case-insensitive substring over the
// given fields. A blank query matches everything.
export function matchesQuery(query: string, ...fields: (string | undefined)[]): boolean {
  const q = query.trim().toLowerCase();
  if (q === "") return true;
  return fields.some((f) => (f ?? "").toLowerCase().includes(q));
}
