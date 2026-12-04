// S-332: jsdom tests for the Workspace explorer. The API module is
// mocked, so these lock the UI wiring: listing render, navigation
// (list + tree + breadcrumbs), upload via input and drop, download,
// create/rename/copy-paste/delete flows, and the asleep-agent notice.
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
}));

import { WorkspaceExplorer } from "./WorkspaceExplorer";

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
  it("lists the workspace root", async () => {
    rendered();
    expect(await screen.findByText("beta.txt")).toBeTruthy();
    expect(env.list).toHaveBeenCalledWith("ag1", "tok", "");
  });

  it("shows the asleep-agent error", async () => {
    env.list = vi.fn().mockRejectedValue(new Error("agent has no running pod — wake it and try again"));
    rendered();
    expect(await screen.findByText(/no running pod/)).toBeTruthy();
  });

  it("navigates into a folder on double-click and back via breadcrumb", async () => {
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.doubleClick(screen.getByText("notes"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
    fireEvent.click(screen.getByRole("button", { name: "workspace" }));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", ""));
  });

  it("expands the tree and shows subfolders", async () => {
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByLabelText("Expand ag1"));
    const tree = screen.getByLabelText("Workspace folder tree");
    await waitFor(() => expect(within(tree).getByText("notes")).toBeTruthy());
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
    const main = document.querySelector(".ws-main") as HTMLElement;
    const drop = new Event("drop", { bubbles: true }) as Event & { dataTransfer: DataTransfer };
    Object.defineProperty(drop, "dataTransfer", { value: { files: [new File(["y"], "dropped.txt")] } });
    fireEvent(main, drop);
    await waitFor(() => expect(env.up).toHaveBeenCalledWith("ag1", "tok", "dropped.txt", expect.any(File)));
  });

  it("downloads the selected file", async () => {
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByText("beta.txt"));
    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    await waitFor(() => expect(env.dl).toHaveBeenCalledWith("ag1", "tok", "beta.txt"));
    expect(env.save).toHaveBeenCalled();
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

  it("renames via the modal", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByText("beta.txt"));
    await user.click(screen.getByRole("button", { name: "Rename / move" }));
    const nameInput = screen.getByPlaceholderText("e.g. report.md");
    fireEvent.change(nameInput, { target: { value: "gamma.txt" } });
    await user.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(env.mv).toHaveBeenCalledWith("ag1", "tok", "beta.txt", "gamma.txt"));
  });

  it("copies and pastes the selection", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByText("beta.txt"));
    await user.click(screen.getByRole("button", { name: "Copy" }));
    await user.click(screen.getByRole("button", { name: "Paste" }));
    await waitFor(() => expect(env.cp).toHaveBeenCalledWith("ag1", "tok", "beta.txt", "beta.txt"));
  });

  it("deletes after typed confirmation", async () => {
    const user = userEvent.setup();
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByText("beta.txt"));
    await user.click(screen.getByRole("button", { name: "Delete" }));
    const typed = await screen.findByLabelText(/to confirm/i);
    await user.type(typed, "beta.txt");
    const deleteButtons = screen.getAllByRole("button", { name: "Delete" });
    await user.click(deleteButtons[deleteButtons.length - 1]);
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
    fireEvent.click(screen.getByText("beta.txt"));
    await user.click(screen.getByRole("button", { name: "Rename / move" }));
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

    fireEvent.click(screen.getByText("beta.txt"));
    fireEvent.click(screen.getByRole("button", { name: "Download" }));
    expect(await screen.findByText("dl boom")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Copy" }));
    fireEvent.click(screen.getByRole("button", { name: "Paste" }));
    expect(await screen.findByText("cp boom")).toBeTruthy();

    const deleteButtons = () => screen.getAllByRole("button", { name: "Delete" });
    fireEvent.click(deleteButtons()[0]);
    const typed = await screen.findByLabelText(/to confirm/i);
    await user.type(typed, "beta.txt");
    const all = deleteButtons();
    fireEvent.click(all[all.length - 1]);
    expect(await screen.findByText("del boom")).toBeTruthy();

    fireEvent.change(screen.getByLabelText("Upload files"), {
      target: { files: [new File(["x"], "z.txt")] },
    });
    expect(await screen.findByText("up boom")).toBeTruthy();
  });

  it("lazy-loads subfolders in the tree", async () => {
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByLabelText("Expand ag1"));
    fireEvent.click(await screen.findByLabelText("Expand notes"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
  });

  it("highlights the drop zone while dragging", () => {
    rendered();
    const main = document.querySelector(".ws-main") as HTMLElement;
    fireEvent.dragOver(main);
    expect(main.className).toContain("dragging");
    fireEvent.dragLeave(main);
    expect(main.className).not.toContain("dragging");
  });

  it("shows the empty state for an empty folder", async () => {
    env.list = vi.fn().mockResolvedValue({ path: "/", entries: [] });
    rendered();
    expect(await screen.findByText("Empty folder")).toBeTruthy();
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

  it("tolerates a failing subfolder listing in the tree", async () => {
    env.list = vi.fn().mockImplementation((_a: string, _t: string, dir: string) =>
      dir === "notes" ? Promise.reject(new Error("boom")) : Promise.resolve({ path: "/", entries }),
    );
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByLabelText("Expand ag1"));
    fireEvent.click(await screen.findByLabelText("Expand notes"));
    await waitFor(() => expect(env.list).toHaveBeenCalledWith("ag1", "tok", "notes"));
  });

  it("navigates via tree clicks and deep breadcrumbs", async () => {
    rendered();
    await screen.findByText("beta.txt");
    // two levels deep: notes -> notes (the mock repeats entries at each level)
    fireEvent.doubleClick(screen.getByText("notes"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
    fireEvent.doubleClick(within(screen.getByRole("table")).getByText("notes"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes/notes"));
    // click the first breadcrumb segment
    fireEvent.click(within(screen.getByLabelText("Workspace path")).getAllByText("notes")[0]);
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
    // tree click on the root item jumps back to root
    fireEvent.click(within(screen.getByLabelText("Workspace folder tree")).getByText("ag1"));
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", ""));
  });

  it("supports the upload button and refresh toolbar actions", async () => {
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

    fireEvent.click(screen.getByText("beta.txt"));
    await user.click(screen.getByRole("button", { name: "Delete" }));
    await screen.findByLabelText(/to confirm/i);
    const cancels = screen.getAllByRole("button", { name: "Cancel" });
    await user.click(cancels[cancels.length - 1]);
    expect(env.del).not.toHaveBeenCalled();
  });
  it("opens the file picker from the keyboard on the drop zone", async () => {
    // S6848 keyboard path: Enter or Space on the drop region opens the picker.
    rendered();
    await screen.findByText("beta.txt");
    const input = screen.getByLabelText("Upload files") as HTMLInputElement;
    const spy = vi.spyOn(input, "click").mockImplementation(() => undefined);
    const zone = screen.getByRole("region", { name: /drop files here/i });
    fireEvent.keyDown(zone, { key: "Enter" });
    expect(spy).toHaveBeenCalledTimes(1);
    fireEvent.keyDown(zone, { key: " " });
    expect(spy).toHaveBeenCalledTimes(2);
    spy.mockRestore();
  });

  it("navigates from the keyboard on a tree item", async () => {
    // S6852: treeitems are focusable and Enter/Space opens the folder.
    rendered();
    await screen.findByText("beta.txt");
    fireEvent.click(screen.getByLabelText("Expand ag1"));
    const tree = screen.getByLabelText("Workspace folder tree");
    await waitFor(() => expect(within(tree).getByText("notes")).toBeTruthy());
    const item = within(tree).getByRole("treeitem", { name: /notes/ });
    fireEvent.keyDown(item, { key: " " });
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
    fireEvent.keyDown(item, { key: "Enter" });
    await waitFor(() => expect(env.list).toHaveBeenLastCalledWith("ag1", "tok", "notes"));
  });
});

