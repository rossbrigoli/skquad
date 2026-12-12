// T-53: jsdom behaviour tests for the notifications page. The transport
// (apiGet/apiPost/apiDelete/apiDeleteWithBody) is mocked, so these lock:
//   1. list rendering with unread/read styling and the unread count title,
//   2. "Mark all as read" wiring to POST /notifications/read-all,
//   3. per-row delete wiring to DELETE /notifications/{id},
//   4. "Delete all" confirmation flow to DELETE /notifications,
//   5. the unread-only filter switching the query,
//   6. the empty state.
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  notifications: [] as unknown[],
  getCalls: [] as string[],
  postCalls: [] as string[],
  deleteCalls: [] as string[],
  deleteAllCalls: [] as string[],
  error: null as Error | null,
}));

vi.mock("next/link", () => ({
  default: ({ href, children }: { href: string; children: React.ReactNode }) => (
    <a href={href}>{children}</a>
  ),
}));

vi.mock("../../components/AuthGate", () => ({
  AuthGate: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../components/AppShell", () => ({
  AppShell: ({ children }: { children: React.ReactNode }) => <>{children}</>,
}));

vi.mock("../../lib/auth", () => ({
  useAuth: () => ({
    token: "tok",
    mode: "token",
    user: { id: "me", email: "me@x", name: "Me", role: "member" },
    authed: true,
  }),
}));

vi.mock("../../lib/api", () => ({
  apiGet: async (path: string) => {
    env.getCalls.push(path);
    if (env.error) throw env.error;
    const params = new URLSearchParams(path.split("?")[1] ?? "");
    if (params.get("unread") === "true") {
      return env.notifications.filter((n) => !(n as { read_at?: string }).read_at);
    }
    return env.notifications;
  },
  apiPost: async (path: string) => {
    env.postCalls.push(path);
    return {};
  },
  apiDelete: async (path: string) => {
    env.deleteCalls.push(path);
  },
  apiDeleteWithBody: async (path: string) => {
    env.deleteAllCalls.push(path);
    return { deleted: env.notifications.length };
  },
}));

import NotificationsPage from "./page";

function notif(over: Record<string, unknown>) {
  return {
    id: `n${Math.random().toString(36).slice(2)}`,
    user_id: "me",
    squad_id: "sq1",
    task_id: "t1",
    type: "task_failed",
    severity: "error",
    message: "Task T-1 failed: agent coder reported an error.",
    created_at: new Date().toISOString(),
    ...over,
  };
}

beforeEach(() => {
  env.notifications = [];
  env.getCalls = [];
  env.postCalls = [];
  env.deleteCalls = [];
  env.deleteAllCalls = [];
  env.error = null;
});

describe("NotificationsPage list (T-53)", () => {
  it("renders notifications with unread styling and unread count in the title", async () => {
    env.notifications = [
      notif({ message: "unread one" }),
      notif({ message: "read one", read_at: new Date().toISOString() }),
    ];
    render(<NotificationsPage />);
    const list = await screen.findByRole("list");
    expect(within(list).getByText("unread one")).toBeInTheDocument();
    expect(within(list).getByText("read one")).toBeInTheDocument();
    expect(within(list).getAllByText("task failed")).toHaveLength(2);
    expect(screen.getByRole("heading", { name: /Notifications — 1 unread/ })).toBeInTheDocument();
    const unreadRow = within(list).getByText("unread one").closest("li");
    const readRow = within(list).getByText("read one").closest("li");
    expect(unreadRow?.className).toContain("notif-unread");
    expect(readRow?.className).toContain("notif-read");
  });

  it("deep-links task notifications through notificationLink", async () => {
    env.notifications = [notif({ message: "linked", task_id: "t9" })];
    render(<NotificationsPage />);
    await screen.findByRole("list");
    expect(screen.getByText("linked")).toHaveAttribute("href", "/squads/sq1/tasks/t9");
  });

  it("shows the empty state when the list is empty", async () => {
    render(<NotificationsPage />);
    expect(await screen.findByText("No notifications")).toBeInTheDocument();
  });

  it("surfaces fetch errors", async () => {
    env.error = new Error("boom");
    render(<NotificationsPage />);
    expect(await screen.findByText("boom")).toBeInTheDocument();
  });
});

describe("NotificationsPage mark all as read (T-53)", () => {
  it("posts read-all and clears the unread count", async () => {
    env.notifications = [notif({})];
    render(<NotificationsPage />);
    await screen.findByRole("list");
    const btn = screen.getByRole("button", { name: "Mark all as read" });
    expect(btn).toBeEnabled();
    await userEvent.click(btn);
    await waitFor(() => expect(env.postCalls).toContain("/notifications/read-all"));
    await waitFor(() =>
      expect(screen.getByRole("heading", { name: "Notifications" })).toBeInTheDocument(),
    );
  });

  it("is disabled when nothing is unread", async () => {
    env.notifications = [notif({ read_at: new Date().toISOString() })];
    render(<NotificationsPage />);
    await screen.findByRole("list");
    expect(screen.getByRole("button", { name: "Mark all as read" })).toBeDisabled();
  });
});

describe("NotificationsPage delete (T-53)", () => {
  it("deletes a single row via DELETE /notifications/{id}", async () => {
    const n = notif({ message: "delete me" });
    env.notifications = [n];
    render(<NotificationsPage />);
    await screen.findByRole("list");
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(env.deleteCalls).toContain(`/notifications/${n.id}`));
    await waitFor(() => expect(screen.queryByText("delete me")).not.toBeInTheDocument());
  });

  it("delete-all asks for confirmation, then DELETEs the collection", async () => {
    env.notifications = [notif({}), notif({ read_at: new Date().toISOString() })];
    render(<NotificationsPage />);
    await screen.findByRole("list");
    await userEvent.click(screen.getByRole("button", { name: "Delete all" }));
    const dialog = await screen.findByRole("dialog", { name: "Delete all notifications" });
    expect(within(dialog).getByText(/permanently removes all 2/)).toBeInTheDocument();
    // The toolbar button shares the label; the confirm action lives in the dialog.
    const confirmBtn = within(dialog).getAllByRole("button", { name: "Delete all" }).at(-1)!;
    await userEvent.click(confirmBtn);
    await waitFor(() => expect(env.deleteAllCalls).toContain("/notifications"));
    await waitFor(() => expect(screen.getByText("No notifications")).toBeInTheDocument());
  });

  it("delete-all is disabled when the list is empty", async () => {
    render(<NotificationsPage />);
    await screen.findByText("No notifications");
    expect(screen.getByRole("button", { name: "Delete all" })).toBeDisabled();
  });
});

describe("NotificationsPage unread filter (T-53)", () => {
  it("switches the query to unread=true", async () => {
    env.notifications = [notif({ message: "u" }), notif({ message: "r", read_at: "now" })];
    render(<NotificationsPage />);
    await screen.findByRole("list");
    await userEvent.selectOptions(screen.getByLabelText("Show"), "unread");
    await waitFor(() =>
      expect(env.getCalls.some((p) => p.includes("unread=true"))).toBe(true),
    );
    await waitFor(() => expect(screen.queryByText("r")).not.toBeInTheDocument());
  });
});
