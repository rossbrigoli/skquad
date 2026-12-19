// S-401: Settings → Resources on one page (sections, index counts, Add
// and Edit per type, one-line empty states, member view).
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

type ModalProps = { resource: { name: string } | null; resourceType?: string; onSaved: () => void; onClose: () => void };

const env = vi.hoisted(() => ({
  role: "platform_admin",
  api: {} as Record<string, { data?: unknown; loading?: boolean; error?: string }>,
  paths: [] as string[],
  refreshed: [] as string[],
  pushed: [] as string[],
}));

vi.mock("next/navigation", () => ({
  useRouter: () => ({ push: (href: string) => env.pushed.push(href) }),
}));

vi.mock("next/link", () => ({
  default: ({ href, children, ...rest }: { href: string; children: React.ReactNode }) => (
    <a href={href} {...rest}>
      {children}
    </a>
  ),
}));
vi.mock("../../../components/DeleteResourceButton", () => ({
  DeleteResourceButton: ({ path }: { path: string }) => <button type="button" data-path={path}>Delete</button>,
}));

function fakeModal(testId: string) {
  return function FakeModal(p: ModalProps) {
    return (
      <div data-testid={testId} data-resource={p.resource?.name ?? ""} data-type={p.resourceType ?? ""}>
        <button type="button" onClick={p.onSaved}>
          Save
        </button>
      </div>
    );
  };
}
vi.mock("../../../components/RestResourcePanel", () => ({ RestResourceModal: fakeModal("rest-modal") }));
vi.mock("../../../components/GitResourcePanel", () => ({ GitResourceModal: fakeModal("git-modal") }));
vi.mock("../../../components/SshResourcePanel", () => ({ SshResourceModal: fakeModal("ssh-modal") }));
vi.mock("../../../components/ResourceRegistryPanel", () => ({ ResourceModal: fakeModal("generic-modal") }));
vi.mock("../../../components/McpServerModal", () => ({ McpServerModal: fakeModal("mcp-modal") }));

vi.mock("../../../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "dev", authed: true, user: { id: "u1", role: env.role } }),
}));

vi.mock("../../../lib/useApi", () => ({
  useApi: (path: string) => {
    env.paths.push(path);
    const entry = env.api[path] ?? { data: [], loading: false, error: "" };
    return {
      data: entry.data ?? null,
      loading: entry.loading ?? false,
      error: entry.error ?? "",
      refresh: () => env.refreshed.push(path),
    };
  },
}));

import ResourcesPage from "./page";

beforeEach(() => {
  env.pushed = [];
  env.role = "platform_admin";
  env.paths = [];
  env.refreshed = [];
  env.api = {
    "/admin/tools?include=grants": {
      data: {
        tools: [
          { name: "exec", enabled: true, description: "Run terminal commands", granted_agents: 2 },
          { name: "web_fetch", enabled: false },
        ],
      },
    },
    "/registry/tools?include=grants": {
      data: [{ id: "t1", name: "jira", status: "active", description: "Ticket lookups", granted_agents: 1 }],
    },
    "/registry/apis?include=grants": {
      data: [
        {
          id: "a1",
          name: "GitHub API",
          status: "active",
          endpoint_config: { base_url: "https://api.github.com" },
          policy_ceiling: { methods: ["GET"] },
          granted_agents: 0,
        },
      ],
    },
    "/registry/mcp": { data: [{ id: "m1", name: "k8s-mcp", status: "active", endpoint_config: { url: "http://mcp:8081" }, drift: { pending: ["x"] } }] },
    "/registry/git?include=grants": { data: [{ id: "g1", name: "Repo", status: "active", endpoint_config: { base_url: "https://github.com" } }] },
    "/registry/ssh?include=grants": { data: [] },
  };
});

describe("Resources page (admin)", () => {
  it("shares one loader across pending lists and waits before reporting no matches", async () => {
    const user = userEvent.setup();
    env.api["/registry/mcp"] = { loading: true };
    env.api["/registry/ssh?include=grants"] = { loading: true };
    const { rerender } = render(<ResourcesPage />);
    expect(screen.getByRole("status")).toHaveTextContent("Loading resources…");
    expect(screen.getByRole("row", { name: /GitHub API/ })).toBeInTheDocument();
    await user.type(screen.getByRole("searchbox", { name: "Filter resources" }), "zzz");
    expect(screen.queryByText(/Nothing matches/)).not.toBeInTheDocument();

    env.api["/registry/mcp"] = { data: [] };
    env.api["/registry/ssh?include=grants"] = { data: [] };
    rerender(<ResourcesPage />);
    expect(screen.queryByText("Loading resources…")).not.toBeInTheDocument();
    expect(screen.getByText(/Nothing matches/)).toBeInTheDocument();
  });

  it("indexes every type with its count and filters them", async () => {
    const user = userEvent.setup();
    render(<ResourcesPage />);
    const nav = screen.getByRole("navigation", { name: "Resource types" });
    const links = within(nav).getAllByRole("link");
    expect(links.map((l) => l.textContent)).toEqual([
      "Tools3",
      "APIs1",
      "MCP servers1",
      "Git repos1",
      "SSH hosts0",
      "Knowledge bases0",
      "Skills0",
      "Project workspaces0",
    ]);
    expect(links[4]).toHaveAttribute("href", "#res-ssh");
    await user.type(within(nav).getByRole("searchbox", { name: "Filter resources" }), "api.github");
    expect(screen.getByRole("row", { name: /GitHub API/ })).toBeInTheDocument();
    expect(screen.queryByRole("row", { name: /^Repo/ })).not.toBeInTheDocument();
  });

  it("lists built-in and registered tools with grants, state and config link", () => {
    render(<ResourcesPage />);
    const tools = screen.getByRole("region", { name: /^Tools/ });
    const exec = within(tools).getByRole("row", { name: /exec/ });
    expect(exec).toHaveTextContent("Run terminal commands");
    expect(exec).toHaveTextContent("2 agents");
    expect(exec).toHaveTextContent("Enabled");
    expect(within(tools).getByRole("row", { name: /web_fetch/ })).toHaveTextContent("Disabled");
    const jira = within(tools).getByRole("row", { name: /jira/ });
    expect(jira).toHaveTextContent("Registered");
    expect(jira).toHaveTextContent("1 agent");
    expect(within(jira).getByRole("link", { name: "Configure jira" })).toHaveAttribute("href", "/settings/resources/tools/t1");
  });

  it("shows detail columns, MCP review counts and one-line empty rows", () => {
    render(<ResourcesPage />);
    const api = screen.getByRole("row", { name: /GitHub API/ });
    expect(api).toHaveTextContent("api.github.com");
    expect(api).toHaveTextContent("No agents");
    expect(api).toHaveTextContent("Not metered");
    const mcp = screen.getByRole("region", { name: /^MCP servers/ });
    expect(within(mcp).getByText("1 to review")).toBeInTheDocument();
    expect(within(mcp).getByRole("link", { name: "Review k8s-mcp tools" })).toHaveAttribute("href", "/settings/resources/mcp/m1");
    // MCP servers are added here and changed on their own page: no Edit, no Delete.
    expect(within(mcp).getAllByRole("button").map((b) => b.textContent)).toEqual(["Add MCP server"]);
    const ssh = screen.getByRole("region", { name: "SSH hosts" });
    expect(ssh).toHaveTextContent("None yet. Governed shell access through the terminal service.");
  });

  it("adds and edits with each type's own form, then refreshes that list", async () => {
    const user = userEvent.setup();
    render(<ResourcesPage />);
    await user.click(screen.getByRole("button", { name: "Add API" }));
    expect(screen.getByTestId("rest-modal")).toHaveAttribute("data-resource", "");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(env.refreshed).toContain("/registry/apis?include=grants");
    expect(screen.queryByTestId("rest-modal")).not.toBeInTheDocument();

    const repo = screen.getByRole("row", { name: /^Repo/ });
    await user.click(within(repo).getByRole("button", { name: "Edit" }));
    expect(screen.getByTestId("git-modal")).toHaveAttribute("data-resource", "Repo");
    expect(within(repo).getByRole("button", { name: "Delete" })).toHaveAttribute("data-path", "/registry/git/g1");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await user.click(screen.getByRole("button", { name: "Add skill" }));
    expect(screen.getByTestId("generic-modal")).toHaveAttribute("data-type", "skills");
  });

  it("keeps the Settings tab bar, with Resources selected", async () => {
    const user = userEvent.setup();
    render(<ResourcesPage />);
    expect(screen.getByRole("heading", { level: 1, name: "Settings" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Resources" })).toHaveAttribute("aria-current", "page");
    await user.click(screen.getByRole("button", { name: "Resources" }));
    expect(env.pushed).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Users" }));
    await user.click(screen.getByRole("button", { name: "Notifications" }));
    expect(env.pushed).toEqual(["/settings?tab=users", "/settings?tab=notifications"]);
  });

  it("adds an MCP server with its own dialog, then refreshes the MCP list", async () => {
    const user = userEvent.setup();
    render(<ResourcesPage />);
    await user.click(screen.getByRole("button", { name: "Add MCP server" }));
    expect(screen.getByTestId("mcp-modal")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(env.refreshed).toContain("/registry/mcp");
    expect(screen.queryByTestId("mcp-modal")).not.toBeInTheDocument();
  });
});

describe("Resources page (member)", () => {
  it("is read-only and does not load built-in tool configs", () => {
    env.role = "user";
    render(<ResourcesPage />);
    expect(screen.getByText(/signed in as/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Add/ })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Edit" })).not.toBeInTheDocument();
    expect(env.paths.some((p) => p.startsWith("/admin/tools"))).toBe(false);
    expect(screen.getByRole("region", { name: "SSH hosts" })).toHaveTextContent("None yet.");
  });
});
