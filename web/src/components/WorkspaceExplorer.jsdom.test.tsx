// S-332: jsdom tests for the Workspace explorer. The API module is
// mocked, so these lock the UI wiring: listing render, navigation
// (name, up row, path bar), upload via input and drop, download,
// create/rename/copy-paste/delete flows, and the asleep-agent notice.
// S-443: one pane, no folder tree; each row carries its own actions.
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const env = vi.hoisted(() => ({
  list: vi.fn(),
  dl: vi.fn(),
  up: vi.fn(),
  mkdir: vi.fn(),
  mv: vi.fn(),
  cp: vi.fn(),
  del: vi.fn(),
  save: vi.fn(),
}));

vi.mock("../lib/workspaceApi", () => ({
  listWorkspace: (...args: unknown[]) => env.list(...args),
  downloadWorkspaceFile: (...args: unknown[]) => env.dl(...args),
  uploadWorkspaceFile: (...args: unknown[]) => env.up(...args),
  mkdirWorkspace: (...args: unknown[]) => env.mkdir(...args),
  moveWorkspace: (...args: unknown[]) => env.mv(...args),
  copyWorkspace: (...args: unknown[]) => env.cp(...args),
  deleteWorkspace: (...args: unknown[]) => env.del(...args),
  saveWorkspaceBlob: (...args: unknown[]) => env.save(...args),
  AgentWakingError: class AgentWakingError extends Error {},
}));

import { WorkspaceExplorer, WsBody } from "./WorkspaceExplorer";

const entries = [
  { name: "notes", type: "dir", size: 0, mtime: "2026-12-01T00:00:00Z" },
  { name: "beta.txt", type: "file", size: 12, mtime: "2026-12-02T00:00:00Z" },
];

beforeEach(() => {
  env.list = vi.fn().mockResolvedValue({ path: "/", entries });
  env.dl = vi.fn().mockResolvedValue(new Blob(["hi"]));
  env.up = vi.fn().mockResolvedValue(undefined);
  env.mkdir = vi.fn().mockResolvedValue({});
  env.mv = vi.fn().mockResolvedValue({});
  env.cp = vi.fn().mockResolvedValue({});
  env.del = vi.fn().mockResolvedValue(undefined);
  env.save = vi.fn();
});

function rendered() {
  return render(<WorkspaceExplorer agentId="ag1" token="tok" />);
}

describe("WorkspaceExplorer", () => {
  it("lists the workspace root, folders first", async () => {
    env.list = vi.fn().mockResolvedValue({
      path: "/",
      entries: [entries[1], { name: "alpha.txt", type: "file", size: 3, mtime: "" }, entries[0]],
    });
    rendered();
    expect(await screen.findByText("beta.txt")).toBeTruthy();
    expect(env.list).toHaveBeenCalledWith("ag1", "tok", "");
    const names = Array.from(document.querySelectorAll(".ws-name-text")).map((n) => n.textContent);
    expect(names).toEqual(["notes", "alpha.txt", "beta.txt"]);
  });

  it("S-455: for a viewer who is not the squad owner, lists nothing and shows a notice", () => {
    render(<WorkspaceExplorer agentId="ag1" token="tok" ownerOnly />);
    expect(screen.getByText("Only the squad owner can open this agent's workspace files.")).toBeTruthy();
    expect(env.list).not.toHaveBeenCalled();
    expect(screen.queryByRole("button", { name: /New folder|New file|Upload/ })).toBeNull();
    expect(screen.queryByRole("table")).toBeNull();
  });

  it("has no folder tree pane", async () => {
    rendered();
    await screen.findByText("beta.txt");
    expect(screen.queryByLabelText("Workspace folder tree")).toBeNull();
    expect(screen.queryByRole("tree")).toBeNull();
  });

  it("S-473: shows progress while the agent wakes, then the files", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const { AgentWakingError } = await import("../lib/workspaceApi");
      const listing = await env.list();
      env.list = vi.fn().mockRejectedValueOnce(new AgentWakingError()).mockResolvedValue(listing);
      rendered();
      expect(await screen.findByText("Waking the agent up…")).toBeTruthy();
      expect(screen.getByRole("status")).toBeTruthy();
      expect(screen.queryByText("Empty folder")).toBeNull();
      await vi.advanceTimersByTimeAsync(3100);
      expect(await screen.findByText("beta.txt")).toBeTruthy();
      expect(screen.queryByText("Waking the agent up…")).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("S-473: shows Loading files… until the first listing arrives", async () => {
    let resolve: (v: unknown) => void = () => undefined;
    const listing = await env.list();
    env.list = vi.fn().mockReturnValue(new Promise((r) => (resolve = r)));
    rendered();
    expect(await screen.findByText("Loading files…")).toBeTruthy();
    resolve(listing);
    expect(await screen.findByText("beta.txt")).toBeTruthy();
  });

  it("shows the asleep-agent error", async () => {
    env.list = vi.fn().mockRejectedValue(new Error("agent has no running pod — wake it and try again"));
    rendered();
    expect(await screen.findByText(/no running pod/)).toBeTruthy();
  });

  it("opens a folder from its name, goes up from the up row and home from the path bar", async () => {
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByRole("button", { name: "notes" }));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
    fireEvent.click(within(await screen.findByRole("table")).getAllByRole("button", { name: "notes" })[0]);
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes/notes"));
    fireEvent.click(await screen.findByRole("button", { name: "Up to notes" }));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
    fireEvent.doubleClick(await screen.findByText("Up to workspace"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", ""));
    fireEvent.doubleClick(await screen.findByText("notes"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
    fireEvent.click(within(screen.getByLabelText("Workspace path")).getByRole("button", { name: "workspace" }));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", ""));
  });

  it("navigates via deep path-bar segments", async () => {
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.doubleClick(await screen.findByText("notes"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
    fireEvent.doubleClick(within(await screen.findByRole("table")).getByText("notes"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes/notes"));
    const path = screen.getByLabelText("Workspace path");
    expect(within(path).getAllByRole("button", { name: "notes" })[1]).toHaveAttribute("aria-current", "page");
    fireEvent.click(within(path).getAllByRole("button", { name: "notes" })[0]);
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
  });

  it("uploads a picked file into the current folder", async () => {
    rendered();
    await screen.findByText("beta.txt");
    const input = screen.getByLabelText("Upload files");
    fireEvent.change(input, { target: { files: [new File(["x"], "gamma.md", { type: "text/markdown" })] } });
    await waitFor(() => expect(env.up).toHaveBeenCalledWith("ag1", "tok", "gamma.md", expect.any(File)));
    expect(await screen.findByText(/Uploaded 1 file/)).toBeTruthy();
  });

  it("uploads dropped files", async () => {
    rendered();
    await screen.findByText("beta.txt");
    const frame = document.querySelector(".ws-frame") as HTMLElement;
    const drop = new Event("drop", { bubbles: true }) as Event & { dataTransfer: DataTransfer };
    Object.defineProperty(drop, "dataTransfer", { value: { files: [new File(["y"], "dropped.txt")] } });
    fireEvent(frame, drop);
    await waitFor(() => expect(env.up).toHaveBeenCalledWith("ag1", "tok", "dropped.txt", expect.any(File)));
  });

  it("downloads a file from its row action and from its name", async () => {
    rendered();
    await screen.findByText("beta.txt");
    expect(screen.queryByRole("button", { name: "Download notes" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Download beta.txt" }));
    await waitFor(() => expect(env.dl).toHaveBeenCalledWith("ag1", "tok", "beta.txt"));
    expect(env.save).toHaveBeenCalled();
    fireEvent.click(screen.getByTitle("Download beta.txt"));
    await waitFor(() => expect(env.dl).toHaveBeenCalledTimes(2));
  });

  it("creates a folder through the modal", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    await user.click(screen.getByRole("button", { name: "New folder" }));
    await user.type(screen.getByPlaceholderText("e.g. report.md"), "reports");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(env.mkdir).toHaveBeenCalledWith("ag1", "tok", "reports"));
  });

  it("renames via the row action", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    await user.click(screen.getByRole("button", { name: "Rename or move beta.txt" }));
    const nameInput = screen.getByPlaceholderText("e.g. report.md");
    fireEvent.change(nameInput, { target: { value: "gamma.txt" } });
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(env.mv).toHaveBeenCalledWith("ag1", "tok", "beta.txt", "gamma.txt"));
  });

  it("copies from the row action, pastes from the bar, and the copy can be cleared", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    expect(screen.queryByRole("button", { name: "Paste" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Copy beta.txt" }));
    expect(screen.getByText(/is copied/)).toBeTruthy();
    await user.click(screen.getByRole("button", { name: "Clear" }));
    expect(screen.queryByRole("button", { name: "Paste" })).toBeNull();
    await user.click(screen.getByRole("button", { name: "Copy beta.txt" }));
    await user.click(screen.getByRole("button", { name: "Paste" }));
    await waitFor(() => expect(env.cp).toHaveBeenCalledWith("ag1", "tok", "beta.txt", "beta.txt"));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Paste" })).toBeNull());
  });

  it("deletes after typed confirmation", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    await user.click(screen.getByRole("button", { name: "Delete beta.txt" }));
    const typed = await screen.findByLabelText(/to confirm/i);
    await user.type(typed, "beta.txt");
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(env.del).toHaveBeenCalledWith("ag1", "tok", "beta.txt"));
  });

  it("surfaces mutation failures", async () => {
    const user = userEvent.setup();
    env.mkdir = vi.fn().mockRejectedValue(new Error("mkdir refused"));
    rendered();
    await screen.findByText("beta.txt");
    await user.click(screen.getByRole("button", { name: "New folder" }));
    await user.type(screen.getByPlaceholderText("e.g. report.md"), "reports");
    await user.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByText("mkdir refused")).toBeTruthy();
  });

  it("creates an empty file through the modal", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    await user.click(screen.getByRole("button", { name: "New file" }));
    await user.type(screen.getByPlaceholderText("e.g. report.md"), "notes.md");
    await user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(env.up).toHaveBeenCalledWith("ag1", "tok", "notes.md", expect.any(Blob)));
  });

  it("rejects names containing slashes in the create modal", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    await user.click(screen.getByRole("button", { name: "New folder" }));
    const nameInput = screen.getByPlaceholderText("e.g. report.md");
    await user.type(nameInput, "a/b");
    expect(screen.getByRole("button", { name: "Create" })).toBeDisabled();
  });

  it("moves to another folder via the rename modal's folder field", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    await user.click(screen.getByRole("button", { name: "Rename or move beta.txt" }));
    fireEvent.change(screen.getByPlaceholderText("e.g. report.md"), { target: { value: "gamma.txt" } });
    fireEvent.change(screen.getByLabelText(/In folder/i), { target: { value: "/sub/" } });
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(env.mv).toHaveBeenCalledWith("ag1", "tok", "beta.txt", "sub/gamma.txt"));
  });

  it("surfaces download, paste, delete and upload failures", async () => {
    const user = userEvent.setup();
    env.dl = vi.fn().mockRejectedValue(new Error("dl boom"));
    env.cp = vi.fn().mockRejectedValue(new Error("cp boom"));
    env.del = vi.fn().mockRejectedValue(new Error("del boom"));
    env.up = vi.fn().mockRejectedValue(new Error("up boom"));
    rendered();
    await screen.findByText("beta.txt");

    fireEvent.click(screen.getByRole("button", { name: "Download beta.txt" }));
    expect(await screen.findByText("dl boom")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Copy beta.txt" }));
    fireEvent.click(screen.getByRole("button", { name: "Paste" }));
    expect(await screen.findByText("cp boom")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Delete beta.txt" }));
    const typed = await screen.findByLabelText(/to confirm/i);
    await user.type(typed, "beta.txt");
    fireEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(await screen.findByText("del boom")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("Upload files"), {
      target: { files: [new File(["x"], "z.txt")] },
    });
    expect(await screen.findByText("up boom")).toBeTruthy();
  });

  it("highlights the drop zone while dragging", () => {
    rendered();
    const frame = document.querySelector(".ws-frame") as HTMLElement;
    fireEvent.dragOver(frame);
    expect(frame.className).toContain("dragging");
    expect(frame.textContent).toContain("Drop to upload into workspace");
    fireEvent.dragLeave(frame);
    expect(frame.className).not.toContain("dragging");
  });

  it("shows the empty state for an empty root", async () => {
    env.list = vi.fn().mockResolvedValue({ path: "/", entries: [] });
    rendered();
    expect(screen.getByRole("status")).toHaveTextContent("Loading files…");
    expect(screen.queryByText("Empty folder")).toBeNull();
    expect(await screen.findByText("Empty folder")).toBeTruthy();
    expect(screen.queryByText("Loading files…")).toBeNull();
  });

  it("an empty subfolder keeps the up row and says it is empty", async () => {
    env.list = vi.fn().mockImplementation((_a: string, _t: string, dir: string) =>
      Promise.resolve({ path: "/", entries: dir === "" ? entries : [] }),
    );
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByRole("button", { name: "notes" }));
    expect(await screen.findByText(/This folder is empty/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Up to workspace" })).toBeTruthy();
  });

  it("downloads on double-click of a file row", async () => {
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.doubleClick(screen.getByText("beta.txt"));
    await waitFor(() => expect(env.dl).toHaveBeenCalledWith("ag1", "tok", "beta.txt"));
  });

  it("uses the fallback text for message-less errors", async () => {
    env.list = vi.fn().mockRejectedValue(new Error(""));
    rendered();
    expect(await screen.findByText("Could not list the workspace.")).toBeTruthy();
  });

  it("supports the upload button and refresh actions", async () => {
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByRole("button", { name: "Upload" })); // opens the (hidden) file input
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => expect(env.list).toHaveBeenCalledTimes(2));
    // an empty file selection is a no-op
    fireEvent.change(screen.getByLabelText("Upload files"), { target: { files: [] } });
    await waitFor(() => expect(env.up).not.toHaveBeenCalled());
  });

  it("cancels the create modal and the delete confirmation", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    await user.click(screen.getByRole("button", { name: "New folder" }));
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("button", { name: "Create" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "Delete beta.txt" }));
    await screen.findByLabelText(/to confirm/i);
    await user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(env.del).not.toHaveBeenCalled();
  });
});

// S-478: the listing area's three states, split out of the explorer.
describe("WsBody", () => {
  it("shows the loader while loading, even for an empty folder", () => {
    render(
      <WsBody loading waking={false} empty>
        <p>table</p>
      </WsBody>,
    );
    expect(screen.getByRole("status")).toHaveTextContent("Loading files…");
    expect(screen.queryByText("Empty folder")).toBeNull();
    expect(screen.queryByText("table")).toBeNull();
  });

  it("shows the empty state for an empty root, else the table", () => {
    const { rerender } = render(
      <WsBody loading={false} waking={false} empty>
        <p>table</p>
      </WsBody>,
    );
    expect(screen.getByText("Empty folder")).toBeTruthy();
    expect(screen.queryByText("table")).toBeNull();
    rerender(
      <WsBody loading={false} waking={false} empty={false}>
        <p>table</p>
      </WsBody>,
    );
    expect(screen.getByText("table")).toBeTruthy();
    expect(screen.queryByText("Empty folder")).toBeNull();
  });
});
