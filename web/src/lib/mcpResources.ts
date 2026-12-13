// S-416: "Add MCP server" form helpers.
//
// Mirrors the control-plane contract for a plain MCP registration
// (server.go createRegistryResource + egresspolicy validateMCPConfig /
// validateMCPCeiling): endpoint_config {url, auth_kind: "bearer"}, a
// write-only auth {token} (mandatory: the control plane lists the
// server's tools through the gateway with it while registering), and an
// optional ceiling. An empty tools_allow is legal and means no tool is
// callable until it is approved on the server's page; every allow entry
// must name a real tool (or a "*" pattern that matches one), which the
// control plane checks against the listed tools.

import { meteringPayload, validateMeteringFields } from "./meteringFields";
import { splitList } from "./restResources";

export type McpServerForm = {
  name: string;
  description: string;
  url: string;
  token: string;
  network: "public" | "internal";
  toolsAllow: string;
  toolsDeny: string;
  ratePerMin: string;
  metered: boolean;
  pricePerCall: string;
};

export function emptyMcpServerForm(): McpServerForm {
  return {
    name: "",
    description: "",
    url: "",
    token: "",
    network: "public",
    toolsAllow: "",
    toolsDeny: "",
    ratePerMin: "",
    metered: false,
    pricePerCall: "",
  };
}

function checkServerUrl(raw: string): string | null {
  let parsed: URL;
  try {
    parsed = new URL(raw.trim());
  } catch {
    return "Server URL must be a full address, such as https://mcp.example.com/mcp";
  }
  if (parsed.protocol !== "https:" && parsed.protocol !== "http:") return "Server URL must start with https:// or http://";
  return null;
}

function checkRate(raw: string): string | null {
  const trimmed = raw.trim();
  if (trimmed === "") return null;
  const n = Number(trimmed);
  if (!Number.isInteger(n) || n <= 0) return "Calls per minute must be a whole number above 0";
  return null;
}

// validateMcpServerForm returns a readable error, or null.
export function validateMcpServerForm(form: McpServerForm): string | null {
  if (form.name.trim() === "") return "Name is required";
  if (form.url.trim() === "") return "Server URL is required";
  const urlError = checkServerUrl(form.url);
  if (urlError) return urlError;
  if (form.token.trim() === "") return "Access token is required: skquad uses it to list the server's tools";
  const rateError = checkRate(form.ratePerMin);
  if (rateError) return rateError;
  return validateMeteringFields({ metered: form.metered, pricePerCall: form.pricePerCall });
}

// buildMcpServerPayload is the POST /registry/mcp body.
export function buildMcpServerPayload(form: McpServerForm): Record<string, unknown> {
  const ceiling: Record<string, unknown> = { egress_class: form.network };
  const allow = splitList(form.toolsAllow);
  const deny = splitList(form.toolsDeny);
  if (allow.length > 0) ceiling.tools_allow = allow;
  if (deny.length > 0) ceiling.tools_deny = deny;
  if (form.ratePerMin.trim() !== "") ceiling.rate_per_min = Number(form.ratePerMin.trim());
  return {
    name: form.name.trim(),
    description: form.description.trim(),
    endpoint_config: { url: form.url.trim(), auth_kind: "bearer" },
    auth: { token: form.token.trim() },
    policy_ceiling: ceiling,
    risk_tier: "medium",
    egress_class: form.network,
    ...meteringPayload({ metered: form.metered, pricePerCall: form.pricePerCall }),
  };
}
