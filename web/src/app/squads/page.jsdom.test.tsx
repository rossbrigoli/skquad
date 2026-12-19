// S-189: jsdom behaviour tests for the Squads list page. Covers the
// admin vs member data paths (/squads?all=true vs /squads), the S-397
// squad cards (owner, mission, agent count and status dots, month-to-date
// cost), empty/error states, and the New-squad modal flow (disabled
// submit, trimmed payload, API error surfacing, refresh on success).
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  user: null as null | { id: string; name?: string; role?: string },
  squads: [] as unknown[] | null,
  dashboard: null as unknown,
  usage: null as unknown,
  error: "",
  apiPost: vi.fn(),
  apiPaths: [] as string[],
  refresh: vi.fn(),
  push: vi.fn(),
}));

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(window.location.search),
  useRouter: () => ({ push: env.push }),
}));

vi.mock("next/link", () => ({
  default: ({ href, children, className }: { href: string; children: React.ReactNode; className?: string }) => (
    <a href={href} className={className}>
      {children}
    </a>
  ),
}));

vi.mock("../../components/PromptTemplatePicker", () => ({
  PromptTemplatePicker: ({ onApply }: { onApply: (content: string) => void }) => (
    <button type="button" onClick={() => onApply("template content")}>
      apply-template
    </button>
  ),
}));

vi.mock("../../lib/auth", () => ({
  useAuth: () => ({ user: env.user, token: "tok", mode: "token", logout: vi.fn() }),
}));

vi.mock("../../lib/api", () => ({
  apiPost: (...args: unknown[]) => env.apiPost(...args),
}));

vi.mock("../../lib/useApi", () => ({
  useApi: (path: string) => {
    env.apiPaths.push(path);
    let data: unknown = null;
    if (path === "/squads" || path === "/squads?all=true") data = env.squads;
    if (path === "/dashboard") data = env.dashboard;
    if (path.startsWith("/dashboard/usage")) data = env.usage;
    return { data, loading: false, error: env.error, refresh: env.refresh };
  },
}));

import SquadsPage from "./page";
import { chooseOption, optionLabels } from "../../test/select";

beforeEach(() => {
  env.user = { id: "u1", name: "Ross" };
  env.squads = [];
  env.dashboard = null;
  env.usage = null;
  env.error = "";
  env.apiPost = vi.fn().mockResolvedValue({ id: "sq9" });
  env.apiPaths = [];
  env.refresh = vi.fn();
  env.push = vi.fn();
});

describe("SquadsPage list states", () => {
  it("member path fetches /squads and renders cards with mission, owner and agents (S-397)", () => {
    env.squads = [
      { id: "sq2", name: "Beta", owner_id: "u7" },
      { id: "sq1", name: "Alpha", mission: "ship it", namespace: "squad-alpha", owner_id: "u1" },
    ];
    env.dashboard = {
      squads: [
        {
          id: "sq1",
          name: "Alpha",
          owner_name: "Ross",
          agents: [
            { id: "a1", squad_id: "sq1", name: "coder", status: "busy" },
            { id: "a2", squad_id: "sq1", name: "tester", status: "idle" },
            { id: "a3", squad_id: "sq1", name: "broken", status: "error" },
          ],
        },
        { id: "sq2", name: "Beta", owner_name: "Ada", agents: [] },
      ],
    };
    env.usage = {
      currency: "USD",
      mtd_start: "2026-12-01",
      days: ["2026-11-30", "2026-12-01"],
      by_squad: [
        {
          id: "sq1",
          name: "Alpha",
          points: [
            { day: "2026-11-30", tokens: 1, cost: 9 },
            { day: "2026-12-01", tokens: 1, cost: 1.5 },
          ],
        },
      ],
      by_agent: [],
      providers: [],
    };
    render(<SquadsPage />);
    expect(env.apiPaths).toContain("/squads");
    expect(env.apiPaths).not.toContain("/squads?all=true");
    const cards = screen.getAllByRole("link");
    // Alphabetical.
    expect(cards.map((c) => c.getAttribute("href"))).toEqual(["/squads/sq1", "/squads/sq2"]);
    const alpha = cards[0];
    expect(alpha).toHaveClass("squad-card");
    expect(alpha.textContent).toContain("ship it");
    expect(alpha.textContent).toContain("Owned by you");
    expect(alpha.querySelector(".squad-card-owner-avatar")).toHaveTextContent("R");
    expect(alpha.querySelector(".squad-card-count")).toHaveTextContent("3 agents");
    expect(alpha.querySelector(".squad-card-dots .sr-only")).toHaveTextContent("1 running, 1 idle, 1 in error");
    // Only December counts towards the month-to-date cost.
    expect(alpha.querySelector(".squad-card-cost")).toHaveTextContent("Dec$1.50");
    // The namespace is no longer shown.
    expect(alpha.textContent).not.toContain("squad-alpha");
    const beta = cards[1];
    expect(beta.textContent).toContain("No mission set");
    expect(beta.textContent).toContain("Owned by Ada");
    expect(beta.querySelector(".squad-card-count")).toHaveTextContent("0 agents");
    expect(beta.querySelector(".squad-card-dots")).toBeNull();
    expect(beta.querySelector(".squad-card-cost")).toHaveTextContent("$0.00");
  });

  it("links empty owned squads directly to first agent setup", () => {
    env.squads = [{ id: "sq1", name: "Alpha", owner_id: "u1" }];
    env.dashboard = { squads: [{ id: "sq1", name: "Alpha", agents: [] }] };
    render(<SquadsPage />);
    expect(screen.getByRole("link", { name: /Add first agent/ })).toHaveAttribute("href", "/squads/sq1?newAgent=1");
  });

  it.each([
    ["Ross", "R"],
    ["Ross Brigoli", "RB"],
    ["Grace Brewster Hopper", "GB"],
  ])("shows initials for the signed-in owner %s as %s", (name, initials) => {
    env.user = { id: "u1", name };
    env.squads = [{ id: "sq1", name: "Alpha", owner_id: "u1" }];
    render(<SquadsPage />);
    const card = screen.getByRole("link", { name: /Alpha/ });
    expect(card.querySelector(".squad-card-owner-avatar")?.textContent).toBe(initials);
  });

  it("admin path fetches /squads?all=true", () => {
    env.user = { id: "u1", name: "Ross", role: "platform_admin" };
    env.squads = [{ id: "sq1", name: "Alpha", owner_id: "u2" }];
    env.dashboard = { squads: [{ id: "sq1", name: "Alpha", owner_name: "Ada", agents: [] }] };
    render(<SquadsPage />);
    expect(env.apiPaths).toContain("/squads?all=true");
    expect(screen.getByRole("link", { name: /Alpha/ }).textContent).toContain("Owned by Ada");
  });

  it("shows the empty state when there are no squads", async () => {
    const user = userEvent.setup();
    render(<SquadsPage />);
    expect(screen.getByText("No squads yet")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "+ Create your first squad" }));
    expect(screen.getByRole("dialog", { name: /New squad/ })).toBeInTheDocument();
  });

  it("surfaces the API error notice", () => {
    env.error = "boom";
    render(<SquadsPage />);
    expect(screen.getByText("boom")).toBeInTheDocument();
  });
});

describe("SquadsPage create modal", () => {
  it("opens from the header button, disables submit until a name is set, posts trimmed fields", async () => {
    const user = userEvent.setup();
    render(<SquadsPage />);
    await user.click(screen.getByRole("button", { name: "+ New squad" }));
    const dialog = screen.getByRole("dialog", { name: /New squad/ });
    const submit = within(dialog).getByRole("button", { name: "Create squad" });
    expect(submit).toBeDisabled();

    await user.type(within(dialog).getByLabelText(/Name/), "  release-team  ");
    await user.type(within(dialog).getByLabelText(/Mission/), "ship releases");
    expect(submit).toBeEnabled();

    await user.click(submit);
    await vi.waitFor(() =>
      expect(env.apiPost).toHaveBeenCalledWith("/squads", "tok", {
        name: "release-team",
        mission: "ship releases",
        prompt: "",
      }),
    );
    // onCreated closes the modal and refreshes the list.
    await vi.waitFor(() => expect(env.refresh).toHaveBeenCalled());
    expect(env.push).toHaveBeenCalledWith("/squads/sq9");
    expect(screen.queryByRole("dialog", { name: /New squad/ })).not.toBeInTheDocument();
  });

  it("applies a template into the context field", async () => {
    const user = userEvent.setup();
    render(<SquadsPage />);
    await user.click(screen.getByRole("button", { name: "+ New squad" }));
    await user.click(screen.getByRole("button", { name: "apply-template" }));
    const dialog = screen.getByRole("dialog", { name: /New squad/ });
    expect(within(dialog).getByLabelText(/Squad context/)).toHaveValue("template content");
    // Manual edits after the template still work (onChange branch).
    await user.type(within(dialog).getByLabelText(/Squad context/), " + extra");
    expect(within(dialog).getByLabelText(/Squad context/)).toHaveValue("template content + extra");
  });

  it("closes via the modal close button without creating", async () => {
    const user = userEvent.setup();
    render(<SquadsPage />);
    await user.click(screen.getByRole("button", { name: "+ New squad" }));
    await user.click(screen.getByRole("button", { name: "Close" }));
    expect(screen.queryByRole("dialog", { name: /New squad/ })).not.toBeInTheDocument();
    expect(env.apiPost).not.toHaveBeenCalled();
  });

  it("shows the API error inside the modal and stays open", async () => {
    env.apiPost = vi.fn().mockRejectedValue(new Error("duplicate name"));
    const user = userEvent.setup();
    render(<SquadsPage />);
    await user.click(screen.getByRole("button", { name: "+ New squad" }));
    const dialog = screen.getByRole("dialog", { name: /New squad/ });
    await user.type(within(dialog).getByLabelText(/Name/), "dup");
    await user.click(within(dialog).getByRole("button", { name: "Create squad" }));
    await vi.waitFor(() =>
      expect(within(dialog).getByText("duplicate name")).toBeInTheDocument(),
    );
    expect(screen.getByRole("dialog", { name: /New squad/ })).toBeInTheDocument();
  });

  it("non-Error rejection falls back to the generic create-failed message", async () => {
    env.apiPost = vi.fn().mockRejectedValue("weird failure");
    const user = userEvent.setup();
    render(<SquadsPage />);
    await user.click(screen.getByRole("button", { name: "+ New squad" }));
    const dialog = screen.getByRole("dialog", { name: /New squad/ });
    await user.type(within(dialog).getByLabelText(/Name/), "x");
    await user.click(within(dialog).getByRole("button", { name: "Create squad" }));
    await vi.waitFor(() =>
      expect(within(dialog).getByText("create failed")).toBeInTheDocument(),
    );
  });
});

describe("SquadsPage fallback paths", () => {
  it("cards render before the dashboard and usage arrive", () => {
    env.squads = [{ id: "sq1", name: "Alpha", owner_id: "u2" }];
    render(<SquadsPage />);
    const card = screen.getByRole("link", { name: /Alpha/ });
    expect(card.textContent).toContain("Owned by another user");
    expect(card.querySelector(".squad-card-count")).toHaveTextContent("0 agents");
    expect(card.querySelector(".squad-card-cost")).toBeNull();
  });

  it("null squads payload renders the empty state", () => {
    env.squads = null;
    render(<SquadsPage />);
    expect(screen.getByText("No squads yet")).toBeInTheDocument();
  });
});

describe("SquadsPage filter (S-426)", () => {
  const seed = () => {
    env.squads = [
      { id: "sq1", name: "Alpha", mission: "ship it", owner_id: "u1" },
      { id: "sq2", name: "Beta", mission: "watch the site", owner_id: "u7" },
      { id: "sq3", name: "Gamma", owner_id: "u7" },
    ];
    env.dashboard = {
      squads: [
        { id: "sq1", name: "Alpha", owner_name: "Ross", agents: [{ id: "a1", squad_id: "sq1", name: "coder", status: "busy" }] },
        { id: "sq2", name: "Beta", owner_name: "Ada", agents: [{ id: "a2", squad_id: "sq2", name: "bot", status: "error" }] },
        { id: "sq3", name: "Gamma", owner_name: "Ada", agents: [] },
      ],
    };
  };
  const shown = () => screen.queryAllByRole("link").map((c) => c.getAttribute("href"));

  it("filters by status with counts, by owner and by search, and clears", async () => {
    seed();
    const user = userEvent.setup();
    render(<SquadsPage />);
    const status = screen.getByRole("group", { name: "Status" });
    expect(within(status).getByRole("button", { name: "All 3" })).toHaveAttribute("aria-pressed", "true");
    expect(within(status).getByRole("button", { name: "Active 1" })).toBeInTheDocument();
    expect(within(status).getByRole("button", { name: "Idle 1" })).toBeInTheDocument();
    await user.click(within(status).getByRole("button", { name: "Error 1" }));
    expect(shown()).toEqual(["/squads/sq2"]);
    await user.click(screen.getByRole("button", { name: "Clear filter" }));
    expect(shown()).toEqual(["/squads/sq1", "/squads/sq2", "/squads/sq3"]);
    expect(screen.queryByRole("button", { name: "Clear filter" })).not.toBeInTheDocument();

    const owner = screen.getByRole("combobox", { name: "Owner" });
    expect(await optionLabels(owner)).toEqual(["All owners", "You", "Ada"]);
    await chooseOption(owner, "u7");
    expect(shown()).toEqual(["/squads/sq2", "/squads/sq3"]);
    expect(within(status).getByRole("button", { name: "All 2" })).toBeInTheDocument();

    await user.type(screen.getByRole("searchbox", { name: "Search squads" }), "site");
    expect(shown()).toEqual(["/squads/sq2"]);
    await user.clear(screen.getByRole("searchbox", { name: "Search squads" }));
    await user.type(screen.getByRole("searchbox", { name: "Search squads" }), "nothing like it");
    expect(screen.getByText("No squads match")).toBeInTheDocument();
  });

  it("has no filter bar without squads", () => {
    render(<SquadsPage />);
    expect(screen.queryByRole("searchbox", { name: "Search squads" })).not.toBeInTheDocument();
  });
});
