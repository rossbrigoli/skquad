// S-189: jsdom behaviour tests for AppShell (previously 0%). Covers:
// primary rail + active route, inbox badge, the flat Squads and Agents
// items (S-397), breadcrumbs, the mobile drawer toggle, and SquadTabs
// visibility per route.
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { collapseKey } from "../lib/collapsible";

const env = vi.hoisted(() => ({
  pathname: "/dashboard",
  search: "",
  inboxUnread: 0,
  user: null as null | { id: string; name?: string; role?: string },
}));

vi.mock("next/link", () => ({
  default: ({ href, children, ...rest }: { href: string; children: React.ReactNode }) => (
    <a href={typeof href === "string" ? href : "#"} {...rest}>
      {children}
    </a>
  ),
}));

vi.mock("next/image", () => ({
  default: ({ src, alt }: { src: string; alt: string }) => (
    <span data-src={src} role="img" aria-label={alt ?? ""} />
  ),
}));

vi.mock("next/navigation", () => ({
  usePathname: () => env.pathname,
  useSearchParams: () => new URLSearchParams(env.search),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ user: env.user, logout: vi.fn(), token: "t", mode: "token" }),
}));

vi.mock("../lib/useAttention", () => ({
  useAttention: () => ({ inboxUnread: env.inboxUnread }),
}));

const DATA: Record<string, unknown> = {
  "/squads": [{ id: "sq1", name: "Alpha Squad" }],
  "/squads?all=true": [
    { id: "sq1", name: "Alpha Squad", owner_id: "u2" },
    { id: "sq2", name: "Beta Squad", owner_id: "u3" },
  ],
  "/users": [
    { id: "u2", name: "Ada", email: "ada@example.com" },
    { id: "u3", email: "bob@example.com" },
  ],
  "/tasks/t9": { id: "t9", task_number: 42 },
  "/dashboard": {
    squads: [
      {
        id: "sq1",
        name: "Alpha Squad",
        agents: [
          { id: "ag1", name: "coder-1" },
          { id: "ag2", name: "review-2" },
        ],
      },
    ],
  },
  "/squads/sq1/agents": [{ id: "ag1", name: "coder-1" }],
};

vi.mock("../lib/useApi", () => ({
  useApi: (path: string) => ({
    data: path ? (DATA[path] ?? null) : null,
    loading: false,
    error: "",
    refresh: vi.fn(),
  }),
}));

vi.mock("./NotificationBell", () => ({
  NotificationBell: () => <div data-testid="bell" />,
}));
vi.mock("./ThemeToggle", () => ({
  ThemeToggle: () => <div data-testid="theme-toggle" />,
}));
vi.mock("./SquadTabs", () => ({
  SquadTabs: () => <div data-testid="squad-tabs" />,
}));
vi.mock("./UserMenu", () => ({
  UserMenu: () => <div data-testid="user-menu" />,
}));

import { AppShell } from "./AppShell";

beforeEach(() => {
  window.localStorage.removeItem(collapseKey("sidebar"));
  env.pathname = "/dashboard";
  env.search = "";
  env.inboxUnread = 0;
  env.user = { id: "u1", name: "Ross" };
});

describe("AppShell primary rail", () => {
  it("keeps the sidebar and top bar mounted while the content changes", async () => {
    const { rerender } = render(<AppShell>Overview</AppShell>);
    const rail = screen.getByRole("navigation", { name: "Primary navigation" });
    const header = screen.getByRole("banner");
    await userEvent.click(screen.getByRole("button", { name: "Collapse sidebar" }));
    env.pathname = "/agents";
    rerender(<AppShell>Agent directory</AppShell>);
    expect(screen.getByRole("navigation", { name: "Primary navigation" })).toBe(rail);
    expect(screen.getByRole("banner")).toBe(header);
    expect(within(rail).getByRole("link", { current: "page" })).toHaveAttribute("href", "/agents");
    expect(screen.getByRole("button", { name: "Expand sidebar" })).toBeInTheDocument();
    expect(screen.getByRole("main")).toHaveTextContent("Agent directory");

    env.pathname = "/squads/sq1/tasks/t9";
    rerender(<AppShell>Task</AppShell>);
    expect(screen.getByTestId("squad-tabs")).toBeInTheDocument();
    expect(header).toHaveTextContent("T-42");
    env.pathname = "/squads/sq1/agents/ag1";
    rerender(<AppShell>Chat</AppShell>);
    expect(screen.queryByTestId("squad-tabs")).not.toBeInTheDocument();
    expect(header).toHaveTextContent("coder-1");
    expect(header).not.toHaveTextContent("T-42");
  });

  it("follows settings query changes in the same navigation rail", () => {
    env.user = { id: "u1", role: "platform_admin" };
    env.pathname = "/settings";
    const { rerender } = render(<AppShell>Settings</AppShell>);
    const rail = within(screen.getByRole("navigation", { name: "Primary navigation" }));
    const selected = () => rail.getByRole("link", { current: "page" });
    expect(selected()).toHaveAttribute("href", "/settings?tab=ai-models");
    env.search = "?tab=access";
    rerender(<AppShell>Users</AppShell>);
    expect(selected()).toHaveAttribute("href", "/settings?tab=users");
    env.search = "?tab=permissions";
    rerender(<AppShell>Permissions</AppShell>);
    expect(selected()).toHaveAttribute("href", "/settings?tab=permissions");
    env.pathname = "/agents";
    rerender(<AppShell>Agents</AppShell>);
    expect(selected()).toHaveAttribute("href", "/agents");
  });

  it("renders brand + nav and marks the active route", () => {
    render(
      <AppShell>
        <p>page body</p>
      </AppShell>,
    );
    const dash = screen.getByRole("link", { name: /Dashboard/ });
    expect(dash).toHaveAttribute("href", "/dashboard");
    expect(dash.className).toContain("active");
    expect(screen.getByRole("link", { name: /Inbox/ }).className).not.toContain("active");
    expect(screen.getByText("page body")).toBeInTheDocument();
  });

  it("shows the unread inbox badge only when > 0", () => {
    const { unmount } = render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    expect(document.querySelector(".nav-badge")).toBeNull();
    unmount();
    env.inboxUnread = 4;
    render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    expect(document.querySelector(".nav-badge")).toHaveTextContent("4");
  });

  it("shows Squads and Agents as plain links with no child items (S-397)", () => {
    env.pathname = "/squads/sq1/board";
    render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    const rail = within(screen.getByRole("navigation", { name: "Primary navigation" }));
    const squads = rail.getByRole("link", { name: "Squads" });
    expect(squads).toHaveAttribute("href", "/squads");
    expect(squads.className).toContain("active");
    expect(rail.getByRole("link", { name: "Agents" })).toHaveAttribute("href", "/agents");
    expect(rail.queryByRole("link", { name: "Alpha Squad" })).not.toBeInTheDocument();
    expect(rail.queryByRole("link", { name: "coder-1" })).not.toBeInTheDocument();
    expect(rail.queryByRole("button", { name: /expand|collapse/i })).not.toBeInTheDocument();
  });

  it("keeps links named and the current route marked when the sidebar is collapsed", async () => {
    env.pathname = "/squads/sq1/agents/ag1";
    env.inboxUnread = 3;
    const { container } = render(<AppShell>Agent</AppShell>);
    await userEvent.click(screen.getByRole("button", { name: "Collapse sidebar", expanded: true }));
    expect(container.querySelector(".shell")).toHaveClass("rail-collapsed");
    expect(screen.getByRole("button", { name: "Expand sidebar", expanded: false })).toBeInTheDocument();
    const rail = within(screen.getByRole("navigation", { name: "Primary navigation" }));
    expect(rail.getByRole("link", { name: "Agents", current: "page" })).toHaveAttribute("href", "/agents");
    expect(rail.getByRole("link", { name: "Squads" })).toHaveAttribute("href", "/squads");
    expect(rail.getByRole("link", { name: "Inbox, 3 unread" })).toHaveAttribute("href", "/inbox");
  });

  it("remembers the sidebar preference across pages and lets the user expand it again", async () => {
    const { unmount } = render(<AppShell>Dashboard</AppShell>);
    await userEvent.click(screen.getByRole("button", { name: "Collapse sidebar" }));
    expect(window.localStorage.getItem(collapseKey("sidebar"))).toBe("0");
    unmount();
    env.pathname = "/squads";
    const { container } = render(<AppShell>Squads</AppShell>);
    expect(container.querySelector(".shell")).toHaveClass("rail-collapsed");
    await userEvent.click(screen.getByRole("button", { name: "Expand sidebar", expanded: false }));
    expect(container.querySelector(".shell")).not.toHaveClass("rail-collapsed");
    expect(screen.getByRole("button", { name: "Collapse sidebar", expanded: true })).toBeInTheDocument();
  });

  it("marks Agents active on an agent page and Squads inactive (S-397)", () => {
    env.pathname = "/squads/sq1/agents/ag1";
    render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    const rail = within(screen.getByRole("navigation", { name: "Primary navigation" }));
    expect(rail.getByRole("link", { name: "Agents" }).className).toContain("active");
    expect(rail.getByRole("link", { name: "Squads" }).className).not.toContain("active");
  });

  it("toggles the tablet drawer open and closed", async () => {
    const { container } = render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    const btn = screen.getByRole("button", { name: "Open menu" });
    expect(btn).toHaveAttribute("aria-expanded", "false");
    await userEvent.click(btn);
    expect(container.querySelector(".shell")).toHaveClass("drawer-open");
    await userEvent.click(screen.getByRole("button", { name: "Close menu" }));
    expect(container.querySelector(".shell")).not.toHaveClass("drawer-open");
  });

  it("renders breadcrumbs with the current page marked", () => {
    env.pathname = "/settings";
    render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    const crumbNav = screen.getByRole("navigation", { name: "Breadcrumb" });
    expect(crumbNav).toHaveTextContent("Settings");
    expect(crumbNav.querySelector('[aria-current="page"]')).toHaveTextContent("Settings");
  });

  it("shows SquadTabs on squad routes but not on agent detail routes", () => {
    env.pathname = "/squads/sq1/board";
    const { unmount } = render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    expect(screen.getByTestId("squad-tabs")).toBeInTheDocument();
    unmount();
    env.pathname = "/squads/sq1/agents/ag1";
    render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    expect(screen.queryByTestId("squad-tabs")).not.toBeInTheDocument();
  });

  it("as a platform admin resolves any squad's name in the breadcrumbs", () => {
    env.user = { id: "u1", name: "Ross", role: "platform_admin" };
    env.pathname = "/squads/sq2/board";
    render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    const crumbs = within(screen.getByRole("navigation", { name: "Breadcrumb" }));
    expect(crumbs.getByRole("link", { name: "Beta Squad" })).toHaveAttribute("href", "/squads/sq2");
  });

  it("closes the open drawer when the route changes", async () => {
    const { container, rerender } = render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open menu" }));
    expect(container.querySelector(".shell")).toHaveClass("drawer-open");
    env.pathname = "/settings";
    rerender(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    expect(container.querySelector(".shell")).not.toHaveClass("drawer-open");
  });

  it("shows the T-<n> task ref in breadcrumbs on task routes", () => {
    env.pathname = "/squads/sq1/tasks/t9";
    render(
      <AppShell>
        <p>x</p>
      </AppShell>,
    );
    expect(screen.getByRole("navigation", { name: "Breadcrumb" })).toHaveTextContent("T-42");
  });

  it("highlights only Resources on its nested Settings route", () => {
    env.pathname = "/settings/resources";
    render(<AppShell>Resources</AppShell>);
    const rail = within(screen.getByRole("navigation", { name: "Primary navigation" }));
    expect(rail.getByRole("link", { current: "page" })).toHaveAttribute("href", "/settings/resources");
  });
});

describe("AppShell phone navigation", () => {
  beforeEach(() => {
    vi.stubGlobal("matchMedia", () => ({
      matches: true,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }));
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("keeps workspace routes, active agent and unread count in the bottom bar", () => {
    env.pathname = "/squads/sq1/agents/ag1";
    env.inboxUnread = 5;
    render(<AppShell>Agent</AppShell>);
    const bar = within(screen.getByRole("navigation", { name: "Primary navigation" }));
    expect(bar.getByRole("link", { name: "Home" })).toHaveAttribute("href", "/dashboard");
    expect(bar.getByRole("link", { name: "Squads" })).toHaveAttribute("href", "/squads");
    expect(bar.getByRole("link", { name: "Agents", current: "page" })).toHaveAttribute("href", "/agents");
    expect(bar.getByRole("link", { name: "Inbox, 5 unread" })).toHaveAttribute("href", "/inbox");
    expect(bar.getByRole("button", { name: "More" })).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("button", { name: "Open menu" })).not.toBeInTheDocument();
  });

  it("opens profile, theme, and permitted links in More", async () => {
    render(<AppShell>Dashboard</AppShell>);
    await userEvent.click(screen.getByRole("button", { name: "More" }));
    const drawer = within(screen.getByRole("dialog", { name: "Navigation menu" }));
    expect(screen.queryByRole("button", { name: /(?:expand|collapse) sidebar/i })).not.toBeInTheDocument();
    expect(drawer.getByTestId("theme-toggle")).toBeInTheDocument();
    expect(drawer.getByTestId("user-menu")).toBeInTheDocument();
    expect(drawer.getByRole("link", { name: "AI providers" })).toHaveAttribute("href", "/settings?tab=providers");
    expect(drawer.queryByRole("link", { name: /Users|AI Models|Templates|Audit trail/ })).not.toBeInTheDocument();
    await userEvent.click(drawer.getByRole("button", { name: "Close menu" }));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("exposes admin setup links and marks the selected settings tab", async () => {
    env.user = { id: "u1", role: "platform_admin" };
    env.pathname = "/settings";
    env.search = "?tab=users";
    render(<AppShell>Settings</AppShell>);
    await userEvent.click(screen.getByRole("button", { name: "More", current: "location" }));
    const drawer = within(screen.getByRole("dialog", { name: "Navigation menu" }));
    expect(drawer.getByRole("link", { name: "AI Models" })).toHaveAttribute("href", "/settings?tab=ai-models");
    expect(drawer.getByRole("link", { current: "page" })).toHaveAttribute("href", "/settings?tab=users");
    expect(drawer.getByRole("link", { name: "Audit trail" })).toHaveAttribute("href", "/audit");
  });
});
