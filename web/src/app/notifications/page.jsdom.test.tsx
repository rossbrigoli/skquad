// T-53: jsdom behaviour tests for the notifications page. The transport
// (apiGetWithTotal/apiPost/apiDelete) and auth are mocked, so these lock:
// the paged fetch query per filter, unread-count title, click-to-read
// round-trip, mark-all-read wiring, checkbox multi-select with
// confirm-gated delete of the selection, and the confirm-gated
// delete-all — including that delete-all is scoped to the /notifications/all
// route and clears the list.
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  notifications: [] as unknown[],
  getCalls: [] as string[],
  postCalls: [] as string[],
  deleteCalls: [] as string[],
  fetchError: null as Error | null,
  postError: null as Error | null,
  deleteError: null as Error | null,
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

vi.mock("../../lib/api", async (importOriginal) => {
  const mod = await importOriginal<typeof import("../../lib/api")>();
  return {
    ...mod,
    apiGetWithTotal: async (path: string) => {
      env.getCalls.push(path);
      if (env.fetchError) throw env.fetchError;
      const params = new URLSearchParams(path.split("?")[1] ?? "");
      const limit = Number.parseInt(params.get("limit") ?? "50", 10);
      const offset = Number.parseInt(params.get("offset") ?? "0", 10);
      const unreadOnly = params.get("unread") === "true";
      const filtered = unreadOnly
        ? env.notifications.filter((n) => !(n as { read_at?: string }).read_at)
        : env.notifications;
      return {
        items: filtered.slice(offset, offset + limit),
        total: filtered.length,
      };
    },
    apiPost: async (path: string) => {
      env.postCalls.push(path);
      if (env.postError) throw env.postError;
      if (path === "/notifications/read-all") {
        const now = new Date().toISOString();
        env.notifications = env.notifications.map((n) => ({
          ...(n as object),
          read_at: now,
        }));
      }
      return {};
    },
    apiDelete: async (path: string) => {
      env.deleteCalls.push(path);
      if (env.deleteError) throw env.deleteError;
      if (path === "/notifications/all") {
        env.notifications = [];
        return;
      }
      const id = path.split("/").pop();
      env.notifications = env.notifications.filter((n) => (n as { id: string }).id !== id);
    },
  };
});

import NotificationsPage from "./page";
import type { AppNotification } from "../../lib/api";
import { chooseOption } from "../../test/select";

const now = () => new Date().toISOString();

function notif(id: string, overrides: Partial<AppNotification> = {}): AppNotification {
  return {
    id,
    user_id: "me",
    squad_id: "sq1",
    type: "task_failed",
    severity: "error",
    message: `Task T-${id} failed`,
    created_at: now(),
    ...overrides,
  };
}

beforeEach(() => {
  env.notifications = [];
  env.getCalls = [];
  env.postCalls = [];
  env.deleteCalls = [];
  env.fetchError = null;
  env.postError = null;
  env.deleteError = null;
});

describe("list states", () => {
  it("shows the loading state before the first response", () => {
    render(<NotificationsPage />);
    expect(screen.getByText("Loading your notifications…")).toBeInTheDocument();
  });

  it("shows the empty state when there is nothing", async () => {
    render(<NotificationsPage />);
    expect(await screen.findByText("No notifications")).toBeInTheDocument();
  });

  it("surfaces a fetch failure as an error notice", async () => {
    env.fetchError = new Error("api down");
    render(<NotificationsPage />);
    expect(await screen.findByText("api down")).toBeInTheDocument();
  });
});

describe("list rendering", () => {
  it("titles with the unread count and renders each message", async () => {
    env.notifications = [notif("a"), notif("b", { read_at: now() })];
    render(<NotificationsPage />);
    expect(
      await screen.findByRole("heading", { name: "Notifications — 1 new" }),
    ).toBeInTheDocument();
    expect(screen.getByText("Task T-a failed")).toBeInTheDocument();
    expect(screen.getByText("Task T-b failed")).toBeInTheDocument();
  });

  it("requests the paged query and re-fetches on the unread filter", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByRole("heading", { name: "Notifications — 1 new" });
    expect(env.getCalls).toContain("/notifications?limit=25");
    await chooseOption(screen.getByLabelText("Show"), "Unread only");
    await vi.waitFor(() =>
      expect(env.getCalls).toContain("/notifications?unread=true&limit=25"),
    );
  });
});

describe("reading", () => {
  it("clicking an unread message marks it read via the API", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByRole("heading", { name: "Notifications — 1 new" });
    await userEvent.click(screen.getByRole("button", { name: "Task T-a failed" }));
    await vi.waitFor(() =>
      expect(env.postCalls).toContain("/notifications/a/read"),
    );
    await vi.waitFor(() =>
      expect(screen.getByRole("heading", { name: "Notifications" })).toBeInTheDocument(),
    );
  });

  it("the explicit Mark read button posts the read route", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    await userEvent.click(screen.getByRole("button", { name: "Mark read" }));
    await vi.waitFor(() => expect(env.postCalls).toContain("/notifications/a/read"));
  });
});

describe("mark all as read", () => {
  it("posts read-all and flips every row", async () => {
    env.notifications = [notif("a"), notif("b")];
    render(<NotificationsPage />);
    await screen.findByRole("heading", { name: "Notifications — 2 new" });
    await userEvent.click(screen.getByRole("button", { name: "Mark all as read" }));
    await vi.waitFor(() => expect(env.postCalls).toContain("/notifications/read-all"));
    await vi.waitFor(() =>
      expect(screen.getByRole("heading", { name: "Notifications" })).toBeInTheDocument(),
    );
  });
});

describe("delete selected", () => {
  it("multi-select enables the button, confirm deletes each id", async () => {
    env.notifications = [notif("a"), notif("b"), notif("c")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    const deleteBtn = screen.getByRole("button", { name: "Delete selected" });
    expect(deleteBtn).toBeDisabled();

    await userEvent.click(screen.getByLabelText("Select: Task T-a failed"));
    await userEvent.click(screen.getByLabelText("Select: Task T-b failed"));
    expect(deleteBtn).toBeEnabled();
    await userEvent.click(deleteBtn);

    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    await vi.waitFor(() => {
      expect(env.deleteCalls).toContain("/notifications/a");
      expect(env.deleteCalls).toContain("/notifications/b");
    });
    await vi.waitFor(() =>
      expect(screen.queryByText("Task T-a failed")).not.toBeInTheDocument(),
    );
    expect(screen.getByText("Task T-c failed")).toBeInTheDocument();
  });

  it("cancel keeps everything", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    await userEvent.click(screen.getByLabelText("Select: Task T-a failed"));
    await userEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(env.deleteCalls).toHaveLength(0);
    expect(screen.getByText("Task T-a failed")).toBeInTheDocument();
  });
});

describe("links and edge paths", () => {
  it("budget notifications deep-link to /costs", async () => {
    env.notifications = [
      notif("b1", { type: "budget_warning", severity: "info", squad_id: "", message: "Budget at 80%" }),
    ];
    render(<NotificationsPage />);
    const link = await screen.findByRole("link", { name: "Budget at 80%" });
    expect(link).toHaveAttribute("href", "/costs");
  });

  it("clicking a read row does not re-mark it", async () => {
    env.notifications = [notif("a", { read_at: now() })];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    expect(screen.queryByRole("button", { name: "Mark read" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Task T-a failed" }));
    expect(env.postCalls).not.toContain("/notifications/a/read");
  });

  it("select-all checkbox selects every visible row and enables delete", async () => {
    env.notifications = [notif("a"), notif("b")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    await userEvent.click(screen.getByLabelText("Select all visible notifications"));
    expect(screen.getByText("2 selected")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Delete selected" })).toBeEnabled();
  });

  it("second page requests the offset query", async () => {
    env.notifications = Array.from({ length: 30 }, (_, i) => notif(`p${i}`));
    render(<NotificationsPage />);
    await screen.findByText("Task T-p0 failed");
    await userEvent.click(screen.getByRole("button", { name: "Next page" }));
    await vi.waitFor(() => expect(env.getCalls).toContain("/notifications?limit=25&offset=25"));
  });

  it("page-size change re-fetches with the new limit", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    await chooseOption(screen.getByLabelText("Items per page"), "10");
    await vi.waitFor(() => expect(env.getCalls).toContain("/notifications?limit=10"));
  });

  it("mark-all failure surfaces an error notice", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    env.postError = new Error("read-all down");
    await userEvent.click(screen.getByRole("button", { name: "Mark all as read" }));
    expect(await screen.findByText("read-all down")).toBeInTheDocument();
  });

  it("delete-selected failure surfaces an error notice", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    await userEvent.click(screen.getByLabelText("Select: Task T-a failed"));
    await userEvent.click(screen.getByRole("button", { name: "Delete selected" }));
    const dialog = await screen.findByRole("dialog");
    env.deleteError = new Error("delete boom");
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(await screen.findByText("delete boom")).toBeInTheDocument();
    expect(screen.getByText("Task T-a failed")).toBeInTheDocument();
  });

  it("delete-all failure surfaces an error notice", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    env.deleteError = new Error("nuke failed");
    await userEvent.click(screen.getByRole("button", { name: "Delete all" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete all" }));
    expect(await screen.findByText("nuke failed")).toBeInTheDocument();
  });

  it("mark-read API failure keeps the optimistic read state", async () => {
    env.notifications = [notif("a")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    env.postError = new Error("read failed silently");
    await userEvent.click(screen.getByRole("button", { name: "Mark read" }));
    await vi.waitFor(() =>
      expect(screen.getByRole("heading", { name: "Notifications" })).toBeInTheDocument(),
    );
  });
});

describe("delete all", () => {
  it("confirm-gated delete-all hits the bulk route and empties the list", async () => {
    env.notifications = [notif("a"), notif("b")];
    render(<NotificationsPage />);
    await screen.findByText("Task T-a failed");
    await userEvent.click(screen.getByRole("button", { name: "Delete all" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete all" }));
    await vi.waitFor(() => expect(env.deleteCalls).toContain("/notifications/all"));
    await vi.waitFor(() =>
      expect(screen.getByText("No notifications")).toBeInTheDocument(),
    );
  });

  it("delete-all is disabled when the list is empty", async () => {
    render(<NotificationsPage />);
    await screen.findByText("No notifications");
    expect(screen.getByRole("button", { name: "Delete all" })).toBeDisabled();
  });
});
