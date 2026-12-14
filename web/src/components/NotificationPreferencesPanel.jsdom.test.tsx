// S-426: Settings > Notifications, drawn like the other settings pages.
// Locks: the three sections with a switch per alert, the loaded mutes,
// the save bar's change count, Discard, Save (sends the muted list), and
// load / save errors.
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  fetch: vi.fn(),
  save: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: { id: "u1" } }),
}));

vi.mock("../lib/notificationPrefs", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../lib/notificationPrefs")>();
  return {
    ...mod,
    fetchNotificationPreferences: (...a: unknown[]) => env.fetch(...a),
    saveNotificationPreferences: (...a: unknown[]) => env.save(...a),
  };
});

import { NotificationPreferencesPanel } from "./NotificationPreferencesPanel";

beforeEach(() => {
  env.fetch = vi.fn().mockResolvedValue({ muted_types: ["task_stuck"] });
  env.save = vi.fn().mockImplementation(async (_t: string, muted: string[]) => ({ muted_types: muted }));
});

const toggle = (name: string) => screen.getByRole("switch", { name });

describe("NotificationPreferencesPanel", () => {
  it("groups the alerts into Tasks, Agents and Budgets with the saved state", async () => {
    render(<NotificationPreferencesPanel />);
    await waitFor(() => expect(toggle("Task stuck")).toHaveAttribute("aria-checked", "false"));
    const tasks = screen.getByRole("region", { name: "Tasks" });
    expect(within(tasks).getAllByRole("switch").map((s) => s.getAttribute("aria-label"))).toEqual([
      "Task blocked / needs you",
      "Task failed",
      "Task stuck",
    ]);
    expect(within(screen.getByRole("region", { name: "Agents" })).getAllByRole("switch")).toHaveLength(1);
    expect(within(screen.getByRole("region", { name: "Budgets" })).getAllByRole("switch")).toHaveLength(2);
    expect(toggle("Task failed")).toHaveAttribute("aria-checked", "true");
    expect(screen.getByText("5 of 6 on")).toBeInTheDocument();
    expect(screen.getByText("All changes saved")).toBeInTheDocument();
  });

  it("counts changes, discards them, and saves the muted list", async () => {
    const user = userEvent.setup();
    render(<NotificationPreferencesPanel />);
    await waitFor(() => expect(toggle("Task stuck")).toHaveAttribute("aria-checked", "false"));
    await user.click(toggle("Budget warning"));
    await user.click(toggle("Task stuck"));
    expect(screen.getByText("2 unsaved changes")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Discard" }));
    expect(toggle("Budget warning")).toHaveAttribute("aria-checked", "true");
    expect(screen.getByRole("button", { name: "Save changes" })).toBeDisabled();

    await user.click(toggle("Agent died"));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    await waitFor(() => expect(env.save).toHaveBeenCalledWith("tok", ["task_stuck", "agent_died"]));
    expect(await screen.findByText("Notification settings saved")).toBeInTheDocument();
  });

  it("shows load and save errors", async () => {
    env.fetch = vi.fn().mockRejectedValue(new Error("offline"));
    const { unmount } = render(<NotificationPreferencesPanel />);
    expect(await screen.findByRole("alert")).toHaveTextContent("Load failed: offline");
    unmount();

    env.fetch = vi.fn().mockResolvedValue({ muted_types: [] });
    env.save = vi.fn().mockRejectedValue(new Error("denied"));
    const user = userEvent.setup();
    render(<NotificationPreferencesPanel />);
    await waitFor(() => expect(toggle("Task failed")).not.toBeDisabled());
    await user.click(toggle("Task failed"));
    await user.click(screen.getByRole("button", { name: "Save changes" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Save failed: denied");
  });
});
