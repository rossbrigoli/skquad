// S-189 / S-400: jsdom behaviour tests for the admin Budget tab. Covers
// the loading and error states and the single Save: dirty gating, every
// invalid field reported at once, platform-before-users write order, the
// clamp notice, partial failures, and the user table (labels, spend).
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  payload: null as unknown,
  getError: null as unknown,
  apiPut: vi.fn(),
}));

vi.mock("../lib/api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../lib/api")>();
  return {
    ...mod,
    apiGet: vi.fn(async () => {
      if (env.getError) throw env.getError;
      return env.payload;
    }),
    apiPut: (...args: unknown[]) => env.apiPut(...args),
  };
});

import { AdminBudgetPanel } from "./AdminBudgetPanel";

const basePayload = {
  platform: {
    default_monthly_usd: 10,
    max_usd: 100,
    platform_monthly_limit_usd: null,
    platform_mtd_cost: 42.5,
  },
  users: [
    {
      user_id: "u1",
      name: "Ada",
      email: "ada@example.com",
      monthly_budget_usd: 20,
      mtd_cost: 5,
      remaining_usd: 15,
      over_budget: false,
    },
    {
      user_id: "u2",
      email: "bob@example.com",
      monthly_budget_usd: 10,
      mtd_cost: 14,
      remaining_usd: -4,
      over_budget: true,
    },
    {
      user_id: "u3",
      monthly_budget_usd: null,
      mtd_cost: 1,
      remaining_usd: null,
      over_budget: false,
    },
  ],
};

beforeEach(() => {
  env.payload = basePayload;
  env.getError = null;
  env.apiPut = vi.fn().mockResolvedValue({});
});

describe("AdminBudgetPanel load states", () => {
  it("shows the loading placeholder before the payload lands", () => {
    render(<AdminBudgetPanel token="tok" />);
    expect(screen.getByText("Loading budgets…")).toBeInTheDocument();
  });

  it("renders the platform limits and the user table once loaded", async () => {
    render(<AdminBudgetPanel token="tok" />);
    expect(await screen.findByLabelText("Default monthly budget")).toHaveValue("10");
    expect(screen.getByLabelText("Maximum per user")).toHaveValue("100");
    expect(screen.getByLabelText("Platform monthly limit")).toHaveValue("");
    expect(screen.getByText(/Spent this month across the platform: USD 42.50/)).toBeInTheDocument();
    expect(screen.getByLabelText("Monthly budget for Ada")).toHaveValue("20");
    expect(screen.getByRole("button", { name: "Save budgets" })).toBeDisabled();
    expect(screen.getByRole("status")).toHaveTextContent("All changes saved");
    // One Save for the tab: no per-row Set buttons.
    expect(screen.queryByRole("button", { name: "Set" })).not.toBeInTheDocument();
  });

  it("shows the error notice when loading fails with no data", async () => {
    env.getError = new Error("403 forbidden");
    render(<AdminBudgetPanel token="tok" />);
    expect(await screen.findByText("403 forbidden")).toBeInTheDocument();
  });
});

describe("AdminBudgetPanel user table", () => {
  it("labels users by name, email or id and shows spend against budget", async () => {
    render(<AdminBudgetPanel token="tok" />);
    await screen.findByText("Ada");
    const rows = screen.getAllByRole("row").slice(1);
    expect(rows).toHaveLength(3);
    expect(within(rows[0]).getByText("ada@example.com")).toBeInTheDocument();
    expect(rows[0]).toHaveTextContent("USD 5.00");
    expect(rows[0]).toHaveTextContent("USD 15.00 left");
    expect(within(rows[0]).getByRole("meter", { name: "Spend for Ada" })).toHaveAttribute("value", "25");
    expect(rows[1]).toHaveTextContent("bob@example.com");
    expect(rows[1]).toHaveTextContent("Over by USD 4.00");
    expect(within(rows[1]).getByRole("meter")).toHaveAttribute("value", "100");
    expect(rows[1].querySelector(".budget-spend-bar")).toHaveClass("is-over");
    expect(rows[1].querySelector(".budget-spend-bar")).toHaveAttribute("aria-hidden", "true");
    expect(rows[2]).toHaveTextContent("u3");
    expect(rows[2]).toHaveTextContent("No budget");
    expect(within(rows[2]).queryByRole("meter")).not.toBeInTheDocument();
  });
});

describe("AdminBudgetPanel single save", () => {
  it("saves knob and user changes together, platform first", async () => {
    const user = userEvent.setup();
    env.apiPut = vi.fn().mockResolvedValue({ clamped_user_budgets: 0 });
    render(<AdminBudgetPanel token="tok" />);
    await user.type(await screen.findByLabelText("Platform monthly limit"), "500");
    const ada = screen.getByLabelText("Monthly budget for Ada");
    await user.clear(ada);
    await user.type(ada, "30");
    expect(screen.getByRole("status")).toHaveTextContent("Unsaved changes");
    await user.click(screen.getByRole("button", { name: "Save budgets" }));

    expect(env.apiPut).toHaveBeenCalledTimes(2);
    expect(env.apiPut.mock.calls[0]).toEqual(["/admin/budgets/platform", "tok", { platform_monthly_limit_usd: 500 }]);
    expect(env.apiPut.mock.calls[1]).toEqual(["/admin/budgets/users/u1", "tok", { monthly_budget_usd: 30 }]);
    expect(await screen.findByText("Saved 2 changes.")).toBeInTheDocument();
  });

  it("reports the clamp when a lower maximum brings budgets down", async () => {
    const user = userEvent.setup();
    env.apiPut = vi.fn().mockResolvedValue({ clamped_user_budgets: 2 });
    render(<AdminBudgetPanel token="tok" />);
    const max = await screen.findByLabelText("Maximum per user");
    await user.clear(max);
    await user.type(max, "15");
    await user.click(screen.getByRole("button", { name: "Save budgets" }));
    expect(await screen.findByText("Saved 1 change. 2 user budgets were brought down to the new maximum.")).toBeInTheDocument();
  });

  it("reports every invalid field and sends nothing", async () => {
    const user = userEvent.setup();
    render(<AdminBudgetPanel token="tok" />);
    await user.type(await screen.findByLabelText("Default monthly budget"), "x");
    const ada = screen.getByLabelText("Monthly budget for Ada");
    await user.clear(ada);
    const bob = screen.getByLabelText("Monthly budget for bob@example.com");
    await user.clear(bob);
    await user.type(bob, "250");
    await user.click(screen.getByRole("button", { name: "Save budgets" }));

    expect(env.apiPut).not.toHaveBeenCalled();
    expect(screen.getByRole("status")).toHaveTextContent("3 fields need attention");
    expect(screen.getByText("Amount must be a number or left empty for no limit.")).toBeInTheDocument();
    expect(screen.getByText("Enter an amount. Users without one follow the default budget.")).toBeInTheDocument();
    expect(screen.getByText("Above the maximum of 100.00.")).toBeInTheDocument();
    expect(ada).toHaveAttribute("aria-invalid", "true");
  });

  it("keeps a failed row as typed and marks it", async () => {
    const user = userEvent.setup();
    env.apiPut = vi.fn(async (path: string) => {
      if (path.endsWith("/u2")) throw new Error("budget_exceeds_max");
      return {};
    });
    render(<AdminBudgetPanel token="tok" />);
    const ada = await screen.findByLabelText("Monthly budget for Ada");
    await user.clear(ada);
    await user.type(ada, "25");
    const bob = screen.getByLabelText("Monthly budget for bob@example.com");
    await user.clear(bob);
    await user.type(bob, "40");
    await user.click(screen.getByRole("button", { name: "Save budgets" }));

    expect(await screen.findByText("budget_exceeds_max")).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent("1 field needs attention");
    expect(screen.getByLabelText("Monthly budget for bob@example.com")).toHaveValue("40");
  });

  it("stops before user budgets when the platform write fails", async () => {
    const user = userEvent.setup();
    env.apiPut = vi.fn().mockRejectedValue(new Error("boom"));
    render(<AdminBudgetPanel token="tok" />);
    await user.type(await screen.findByLabelText("Platform monthly limit"), "500");
    const ada = screen.getByLabelText("Monthly budget for Ada");
    await user.clear(ada);
    await user.type(ada, "30");
    await user.click(screen.getByRole("button", { name: "Save budgets" }));
    expect(await screen.findByText("boom")).toBeInTheDocument();
    expect(env.apiPut).toHaveBeenCalledTimes(1);
  });
});
