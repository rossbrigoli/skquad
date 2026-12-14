import { describe, expect, it } from "vitest";
import { buildMcpServerPayload, emptyMcpServerForm, validateMcpServerForm, type McpServerForm } from "./mcpResources";

function form(over: Partial<McpServerForm> = {}): McpServerForm {
  return { ...emptyMcpServerForm(), name: "linear", url: "https://mcp.example.com/mcp", token: "tok-fake", ...over };
}

describe("validateMcpServerForm", () => {
  it("accepts the required fields alone", () => {
    expect(validateMcpServerForm(form())).toBeNull();
  });

  it("names the first missing or wrong field", () => {
    expect(validateMcpServerForm(form({ name: " " }))).toBe("Name is required");
    expect(validateMcpServerForm(form({ url: "" }))).toBe("Server URL is required");
    expect(validateMcpServerForm(form({ url: "mcp.example.com" }))).toMatch(/full address/);
    expect(validateMcpServerForm(form({ url: "ftp://mcp.example.com" }))).toMatch(/https:\/\//);
    expect(validateMcpServerForm(form({ token: "" }))).toMatch(/^Access token is required/);
    expect(validateMcpServerForm(form({ ratePerMin: "1.5" }))).toMatch(/whole number/);
    expect(validateMcpServerForm(form({ ratePerMin: "0" }))).toMatch(/whole number/);
    expect(validateMcpServerForm(form({ metered: true, pricePerCall: "" }))).toMatch(/price per call/i);
  });
});

describe("buildMcpServerPayload", () => {
  it("sends the control plane's MCP shape with a bearer token", () => {
    expect(buildMcpServerPayload(form({ name: " linear ", description: " Issues " }))).toEqual({
      name: "linear",
      description: "Issues",
      endpoint_config: { url: "https://mcp.example.com/mcp", auth_kind: "bearer" },
      auth: { token: "tok-fake" },
      policy_ceiling: { egress_class: "public" },
      risk_tier: "medium",
      egress_class: "public",
      metered: false,
    });
  });

  it("adds the optional limits and billing only when set", () => {
    const payload = buildMcpServerPayload(
      form({
        network: "internal",
        toolsAllow: "search_issues\nget_*",
        toolsDeny: "delete_*, ",
        ratePerMin: "30",
        metered: true,
        pricePerCall: "0.02",
      }),
    );
    expect(payload.policy_ceiling).toEqual({
      egress_class: "internal",
      tools_allow: ["search_issues", "get_*"],
      tools_deny: ["delete_*"],
      rate_per_min: 30,
    });
    expect(payload.egress_class).toBe("internal");
    expect(payload.metered).toBe(true);
    expect(payload.price_per_call).toBe(0.02);
  });
});
