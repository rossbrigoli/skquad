// S-235: New Task dialog tests — the dialog gets the `wider` sizing
// (~50% bigger, matching New Squad/New Agent) and an "Attach image"
// control that reuses the S-194 upload flow: upload into the squad,
// then post the attachment onto the new task's thread. The control is
// locked until an assignee is picked (thread messages need a recipient).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import SquadBoardPage, { TaskCreateModal } from "./page";
import * as api from "../../../../lib/api";
import { pickOption, selectedValue } from "../../../../test/select";

vi.mock("next/link", () => ({
  default: ({ href, children, className }: { href: string; children: React.ReactNode; className?: string }) => (
    <a href={href} className={className}>
      {children}
    </a>
  ),
}));

vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(window.location.search),
  useParams: () => ({ id: "s1" }),
  useRouter: () => ({ push: vi.fn() }),
}));

const agents = vi.hoisted(() => [] as api.Agent[]);
const readyAgent: api.Agent = { id: "a1", squad_id: "s1", name: "Bob", ai_model_id: "m1", identity_id: "i1" };

vi.mock("../../../../lib/useApi", () => ({
  useApi: (path: string) => ({
    data: path === "/squads/s1/agents" ? agents : null,
    loading: false,
    error: "",
    refresh: () => undefined,
  }),
}));

vi.mock("../../../../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token", user: null, authed: true }),
}));

vi.mock("../../../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../../../lib/api")>();
  return {
    ...actual,
    apiPost: vi.fn(async () => ({ id: "t9" })),
    apiUploadImage: vi.fn(async () => ({
      id: "up1",
      filename: "shot.png",
      content_type: "image/png",
      size_bytes: 4,
      url: "/api/v1/uploads/up1",
    })),
  };
});

function renderModal() {
  return render(
    <TaskCreateModal
      columnLabel="Backlog"
      agents={[readyAgent]}
      squadId="s1"
      token="tok"
      targetStatus="backlog"
      onClose={() => undefined}
      onCreated={vi.fn()}
    />,
  );
}

beforeEach(() => {
  vi.mocked(api.apiPost).mockClear();
  vi.mocked(api.apiUploadImage).mockClear();
});

describe("task shortcut after agent creation", () => {
  afterEach(() => {
    agents.length = 0;
    window.history.replaceState(null, "", "/");
  });

  it("preselects the new squad agent after a cache refresh and clears only assign on submission", async () => {
    window.history.replaceState(null, "", "/squads/s1/board?assign=a1&view=all#tasks");
    const { rerender } = render(<SquadBoardPage />);
    expect(screen.getByRole("heading", { name: "New task → To do" })).toBeInTheDocument();
    agents.push(readyAgent);
    rerender(<SquadBoardPage />);
    expect(selectedValue(screen.getByLabelText(/Assignee/))).toBe("a1");
    expect(api.apiPost).not.toHaveBeenCalled();

    fireEvent.change(screen.getByLabelText(/Title/), { target: { value: "First task" } });
    fireEvent.click(screen.getByRole("button", { name: "Create task" }));
    await waitFor(() => expect(window.location.search).toBe("?view=all"));
    expect(window.location.hash).toBe("#tasks");
    expect(api.apiPost).toHaveBeenCalledWith(
      "/squads/s1/board/tasks", "tok", expect.objectContaining({ status: "todo", assignee_agent_id: "a1" }),
    );
  });

  it("ignores agents outside this squad, consumes the shortcut on cancel and leaves later tasks unassigned", () => {
    agents.push({ ...readyAgent, squad_id: "s2" });
    window.history.replaceState(null, "", "/squads/s1/board?assign=a1&view=all");
    render(<SquadBoardPage />);
    expect(selectedValue(screen.getByLabelText(/Assignee/))).toBe("");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(window.location.search).toBe("?view=all");
    agents[0].squad_id = "s1";
    fireEvent.click(screen.getByRole("button", { name: "+ Add task" }));
    expect(selectedValue(screen.getByLabelText(/Assignee/))).toBe("");
    expect(api.apiPost).not.toHaveBeenCalled();
  });

  it("keeps the user's choice when the agent list refreshes", () => {
    agents.push(readyAgent);
    window.history.replaceState(null, "", "/squads/s1/board?assign=a1");
    const { rerender } = render(<SquadBoardPage />);
    pickOption(screen.getByLabelText(/Assignee/), "");
    rerender(<SquadBoardPage />);
    expect(selectedValue(screen.getByLabelText(/Assignee/))).toBe("");
  });

  it("leaves an unfinished agent unassigned even via a shortcut and allows saving the task", async () => {
    agents.push({ id: "a1", squad_id: "s1", name: "Bob" });
    window.history.replaceState(null, "", "/squads/s1/board?assign=a1");
    render(<SquadBoardPage />);
    expect(selectedValue(screen.getByLabelText(/Assignee/))).toBe("");
    expect(screen.getByText(/finish AI setup in Agents/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Attach image/ })).toBeDisabled();
    fireEvent.change(screen.getByLabelText(/Title/), { target: { value: "Plan work" } });
    fireEvent.click(screen.getByRole("button", { name: "Create task" }));
    await waitFor(() => expect(window.location.search).toBe(""));
    expect(api.apiPost).toHaveBeenCalledWith(
      "/squads/s1/board/tasks", "tok", expect.objectContaining({ assignee_agent_id: "" }),
    );
  });

  it("disables agents awaiting identity setup while keeping connected agents selectable", () => {
    agents.push(readyAgent, { id: "a2", squad_id: "s1", name: "Sam", ai_model_id: "m1" });
    render(<SquadBoardPage />);
    fireEvent.click(screen.getByRole("button", { name: "+ Add task" }));
    const assignee = screen.getByLabelText(/Assignee/);
    fireEvent.click(assignee);
    expect(screen.getByRole("option", { name: /Sam · Setup needed/ })).toHaveAttribute("aria-disabled", "true");
    pickOption(assignee, "a1");
    expect(selectedValue(assignee)).toBe("a1");
  });
});

describe("dialog sizing (requirement 6)", () => {
  it("uses the wider modal variant (~50% bigger)", () => {
    renderModal();
    const card = document.querySelector(".modal-card");
    expect(card?.className).toContain("modal-wider");
  });
});

describe("attach image (requirement 6)", () => {
  it("is disabled until an assignee is selected", () => {
    renderModal();
    const attach = screen.getByRole("button", { name: /Attach image/ });
    expect(attach).toBeDisabled();
    pickOption(screen.getByLabelText(/Assignee/), "a1");
    expect(screen.getByRole("button", { name: /Attach image/ })).toBeEnabled();
  });

  it("uploads the picked file and posts it to the new task's thread on submit", async () => {
    renderModal();
    pickOption(screen.getByLabelText(/Assignee/), "a1");
    fireEvent.change(document.querySelector('input[type="file"]')!, {
      target: { files: [new File(["data"], "shot.png", { type: "image/png" })] },
    });
    expect(screen.getByText("shot.png")).toBeInTheDocument();

    fireEvent.change(screen.getByLabelText(/Title/), { target: { value: "Broken header" } });
    fireEvent.click(screen.getByRole("button", { name: "Create task" }));

    await waitFor(() => expect(vi.mocked(api.apiUploadImage)).toHaveBeenCalled());
    const posts = vi.mocked(api.apiPost).mock.calls.map((c) => c[0]);
    expect(posts).toContain("/squads/s1/board/tasks");
    expect(posts).toContain("/tasks/t9/messages");
    const messageCall = vi.mocked(api.apiPost).mock.calls.find((c) => c[0] === "/tasks/t9/messages");
    expect((messageCall?.[2] as { attachments: string[] }).attachments).toEqual(["up1"]);
  });

  it("skips the attachment flow when no file was picked", async () => {
    renderModal();
    fireEvent.change(screen.getByLabelText(/Title/), { target: { value: "Plain task" } });
    fireEvent.click(screen.getByRole("button", { name: "Create task" }));
    await waitFor(() =>
      expect(vi.mocked(api.apiPost).mock.calls.some((c) => c[0] === "/squads/s1/board/tasks")).toBe(true),
    );
    expect(vi.mocked(api.apiUploadImage)).not.toHaveBeenCalled();
  });

  it("rejects non-image files client-side", () => {
    renderModal();
    pickOption(screen.getByLabelText(/Assignee/), "a1");
    fireEvent.change(document.querySelector('input[type="file"]')!, {
      target: { files: [new File(["data"], "notes.txt", { type: "text/plain" })] },
    });
    expect(screen.getByText(/Only PNG, JPEG, GIF and WebP/)).toBeInTheDocument();
    expect(screen.queryByText("notes.txt")).not.toBeInTheDocument();
  });
});
