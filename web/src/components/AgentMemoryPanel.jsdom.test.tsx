// S-355: jsdom behaviour tests for AgentMemoryPanel. S-444 reworked the
// tab: summary counts, search and filters, memory cards (source,
// folding, task link), "Show older memories", and the import in an "Add
// memories" dialog (payload, result note, refresh, errors,
// validation-gated button, file parsing). S-447: no review states;
// Delete with a confirm that quotes the memory.
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  paths: [] as string[],
  list: null as unknown,
  loading: false,
  error: "",
  refresh: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token" }),
}));

vi.mock("../lib/useApi", () => ({
  useApi: (path: string) => {
    // Only the memory list: the tidy-up card's own calls are not counted.
    if (path.includes("/memory?")) state.paths.push(path);
    return {
    data: state.list,
    loading: state.loading,
    error: state.error,
    refresh: state.refresh,
    };
  },
}));

vi.mock("../lib/api", () => {
  class ApiError extends Error {
    status: number;
    body: unknown;
    constructor(status: number, message: string, body?: unknown) {
      super(message);
      this.name = "ApiError";
      this.status = status;
      this.body = body;
    }
  }
  return { apiPost: vi.fn(), apiDelete: vi.fn(), ApiError };
});

import { apiDelete, apiPost, ApiError } from "../lib/api";
import { AgentMemoryPanel } from "./AgentMemoryPanel";
import type { AgentMemoryEntry, MemoryListResponse } from "../lib/agentMemory";

const mockedPost = vi.mocked(apiPost);
const mockedDelete = vi.mocked(apiDelete);

function entry(overrides: Partial<AgentMemoryEntry> = {}): AgentMemoryEntry {
  return {
    id: "mem-1",
    agent_id: "ag-1",
    content: "The user prefers UTC timestamps",
    trust_level: "trusted_user",
    provenance: "migrated",
    review_status: "approved",
    created_at: "2026-12-11T00:00:00Z",
    ...overrides,
  };
}

function listResponse(memories: AgentMemoryEntry[]): MemoryListResponse {
  return { memories };
}

beforeEach(() => {
  state.list = null;
  state.loading = false;
  state.error = "";
  state.refresh.mockReset();
  state.paths = [];
  mockedPost.mockReset();
  mockedDelete.mockReset();
});

describe("stored memory list", () => {
  it("shows the empty state with a way to add memories", async () => {
    state.list = listResponse([]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.getByText("Nothing remembered yet")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Add memories" }));
    expect(screen.getByRole("dialog", { name: "Add memories" })).toBeInTheDocument();
  });

  it("S-455: offers no Add button to a viewer who cannot import", () => {
    state.list = listResponse([]);
    const { unmount } = render(<AgentMemoryPanel agentId="ag-1" canAdd={false} />);
    expect(screen.getByText("Nothing remembered yet")).toBeInTheDocument();
    expect(screen.queryByText(/You can also give it facts/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add memories" })).not.toBeInTheDocument();
    unmount();
    state.list = listResponse([entry()]);
    render(<AgentMemoryPanel agentId="ag-1" canAdd={false} />);
    expect(screen.getAllByTestId("memory-entry")).toHaveLength(1);
    expect(screen.queryByRole("button", { name: "Add memories" })).not.toBeInTheDocument();
  });

  it("S-461: offers a tidy-up when the server supports it, and a Tidied filter for merged memories", async () => {
    state.list = { memories: [entry(), entry({ id: "mem-2", provenance: "compact", content: "Merged" })], compaction_supported: true };
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.getByRole("region", { name: "Tidy up memory" })).toBeInTheDocument();
    expect(screen.getByText("From a tidy-up")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Tidied 1" }));
    expect(screen.getAllByTestId("memory-entry")).toHaveLength(1);
  });

  it("S-461: no tidy-up without server support, and no Tidied filter without merged memories", () => {
    state.list = listResponse([entry(), entry({ id: "mem-2" })]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.queryByRole("region", { name: "Tidy up memory" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Tidied/ })).not.toBeInTheDocument();
  });

  it("shows the error state when the list call failed", () => {
    state.error = "403 forbidden";
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.getByText(/Memory unavailable: 403 forbidden/)).toBeInTheDocument();
  });

  it("labels each row by where it came from, trust, tags and task, with no review state", async () => {
    state.list = listResponse([
      entry({ metadata: { tags: ["migrated", "prefs"] } }),
      entry({
        id: "mem-2",
        content: "archived transcript…",
        trust_level: "raw_model_output",
        provenance: "chat_reset",
        review_status: "pending_review",
      }),
      entry({
        id: "mem-3",
        content: "a task lesson",
        trust_level: "agent_generated",
        provenance: "task_completion",
        review_status: "rejected",
        squad_id: "sq-1",
        source_task_id: "t-9",
      }),
    ]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    const cards = screen.getAllByTestId("memory-entry");
    expect(cards).toHaveLength(3);
    expect(within(cards[0]).getByText("Imported")).toBeInTheDocument();
    expect(within(cards[0]).queryByText("Approved")).toBeNull();
    expect(within(cards[0]).getByText("#prefs")).toBeInTheDocument();
    // The import's own "migrated" tag is noise to the owner.
    expect(within(cards[0]).queryByText("#migrated")).toBeNull();
    expect(within(cards[1]).getByText("From a chat")).toBeInTheDocument();
    expect(within(cards[1]).queryByText("Pending review")).toBeNull();
    // S-474: trust and the task link live in the expanded row.
    expect(within(cards[1]).queryByText("trust: raw model output")).toBeNull();
    await userEvent.click(within(cards[1]).getByRole("button", { name: "Show more" }));
    expect(within(cards[1]).getByText("trust: raw model output")).toBeInTheDocument();
    expect(within(cards[2]).getByText("From a task")).toBeInTheDocument();
    expect(within(cards[2]).queryByText("Rejected")).toBeNull();
    await userEvent.click(within(cards[2]).getByRole("button", { name: "Show more" }));
    expect(within(cards[2]).getByRole("link", { name: "Open the task" })).toHaveAttribute("href", "/squads/sq-1/tasks/t-9");
  });

  it("sums the memories by source", () => {
    state.list = listResponse([
      entry(),
      entry({ id: "m2", provenance: "task_completion", review_status: "pending_review" }),
      entry({ id: "m3", provenance: "task_completion" }),
      entry({ id: "m4", provenance: "chat_reset" }),
    ]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    const summary = screen.getByLabelText("Memory summary");
    const stat = (label: string) => within(summary).getByText(label).previousSibling?.textContent;
    expect(stat("memories")).toBe("4");
    expect(stat("From tasks")).toBe("2");
    expect(stat("From chats")).toBe("1");
    expect(stat("Imported")).toBe("1");
    expect(within(summary).queryByText("Pending review")).toBeNull();
  });

  it("searches content and tags, filters by source, and clears", async () => {
    state.list = listResponse([
      entry({ id: "a", content: "UTC timestamps please", metadata: { tags: ["prefs"] } }),
      entry({ id: "b", content: "deploy via ArgoCD", provenance: "task_completion", review_status: "pending_review" }),
      entry({ id: "c", content: "chat summary", provenance: "chat_reset" }),
    ]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    const search = screen.getByLabelText("Search memories");
    await userEvent.type(search, "argocd");
    expect(screen.getAllByTestId("memory-entry")).toHaveLength(1);
    await userEvent.clear(search);
    await userEvent.type(search, "PREFS");
    expect(screen.getByText("UTC timestamps please")).toBeInTheDocument();
    expect(screen.getAllByTestId("memory-entry")).toHaveLength(1);
    await userEvent.clear(search);

    await userEvent.click(screen.getByRole("button", { name: /^Chats/ }));
    expect(screen.getAllByTestId("memory-entry")).toHaveLength(1);
    expect(screen.getByText("chat summary")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /^All/ }));

    expect(screen.queryByRole("combobox", { name: "Review state" })).toBeNull();
    await userEvent.type(search, "argocd");
    await userEvent.click(screen.getByRole("button", { name: /^Chats/ }));
    expect(screen.queryAllByTestId("memory-entry")).toHaveLength(0);
    expect(screen.getByText("No memory matches these filters.")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(screen.getAllByTestId("memory-entry")).toHaveLength(3);
  });

  it("S-447: deletes a memory after a confirm that quotes it, then refreshes", async () => {
    mockedDelete.mockResolvedValue(undefined);
    state.list = listResponse([
      entry({ id: "keep", content: "keep me" }),
      entry({ id: "gone", content: "The staging   password\nis hunter2" }),
    ]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    await userEvent.click(screen.getByRole("button", { name: "Delete memory: The staging password is hunter2" }));
    const dialog = screen.getByRole("dialog", { name: "Delete this memory?" });
    expect(within(dialog).getByText("The staging password is hunter2")).toBeInTheDocument();
    expect(within(dialog).getByText(/audit log keeps the text, who deleted it and when/)).toBeInTheDocument();
    await userEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    expect(mockedDelete).toHaveBeenCalledWith("/agents/ag-1/memory/gone", "tok");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.getByText("Memory deleted. The agent no longer remembers it.")).toBeInTheDocument();
    expect(state.refresh).toHaveBeenCalled();
  });

  it("S-447: Cancel keeps the memory; a failed delete says why and stays open", async () => {
    state.list = listResponse([entry({ id: "m1", content: "x".repeat(700) })]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    const del = screen.getByRole("button", { name: /^Delete memory: x+…$/ });
    await userEvent.click(del);
    expect(document.querySelector(".memory-delete-quote")?.textContent).toHaveLength(601);
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(mockedDelete).not.toHaveBeenCalled();

    mockedDelete.mockRejectedValueOnce(new ApiError(403, "forbidden"));
    await userEvent.click(del);
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(await screen.findByText("Delete failed: forbidden")).toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Delete this memory?" })).toBeInTheDocument();

    mockedDelete.mockRejectedValueOnce(new Error("network"));
    await userEvent.click(screen.getByRole("button", { name: "Delete" }));
    expect(await screen.findByText("Delete failed.")).toBeInTheDocument();
    expect(state.refresh).not.toHaveBeenCalled();
  });

  it("S-474: shows a one-line preview and expands the row on Show more", async () => {
    const long = "first line of the memory\n" + "x".repeat(500);
    state.list = listResponse([entry({ content: long })]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    const row = screen.getByTestId("memory-entry");
    expect(row.querySelector(".memory-preview")).toHaveTextContent("first line of the memory");
    expect(row.querySelector(".memory-content")).toBeNull();
    const more = within(row).getByRole("button", { name: "Show more" });
    expect(more).toHaveAttribute("aria-expanded", "false");
    await userEvent.click(more);
    expect(row.querySelector(".memory-content")?.textContent).toBe(long);
    expect(row.querySelector(".memory-preview")).toBeEmptyDOMElement();
    const less = within(row).getByRole("button", { name: "Show less" });
    expect(less).toHaveAttribute("aria-expanded", "true");
    expect(document.getElementById(less.getAttribute("aria-controls") ?? "")).not.toBeNull();
    await userEvent.click(less);
    expect(row.querySelector(".memory-content")).toBeNull();
  });

  it("reads older memories a page at a time when the page is full", async () => {
    state.list = listResponse(Array.from({ length: 50 }, (_, i) => entry({ id: `m${i}`, content: `memory ${i}` })));
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(state.paths.at(-1)).toBe("/agents/ag-1/memory?limit=50");
    expect(screen.getByLabelText("Memory summary")).toHaveTextContent("50+");
    await userEvent.click(screen.getByRole("button", { name: "Show older memories" }));
    expect(state.paths.at(-1)).toBe("/agents/ag-1/memory?limit=100");
  });

  it("offers no older page when the list is short", () => {
    state.list = listResponse([entry()]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.queryByRole("button", { name: "Show older memories" })).toBeNull();
  });
});

async function openAddDialog() {
  await userEvent.click(screen.getByRole("button", { name: "Add memories" }));
  return screen.getByRole("dialog", { name: "Add memories" });
}

describe("import flow", () => {
  it("imports textarea entries, closes the dialog and reports the server summary", async () => {
    state.list = listResponse([entry()]);
    mockedPost.mockResolvedValue({ batch_id: "memory-manual", imported: 2, skipped: 1, failed: 0 });
    render(<AgentMemoryPanel agentId="ag-1" />);
    await openAddDialog();

    await userEvent.type(
      screen.getByLabelText("Memory entries to import"),
      "first memory{enter}{enter}second memory",
    );
    await userEvent.click(screen.getByRole("button", { name: "Add 2 memories" }));

    await waitFor(() => expect(mockedPost).toHaveBeenCalledTimes(1));
    expect(mockedPost).toHaveBeenCalledWith("/agents/ag-1/memory/import", "tok", {
      batch_id: "memory-manual",
      items: [
        { content: "first memory", tags: ["migrated"] },
        { content: "second memory", tags: ["migrated"] },
      ],
    });
    expect(await screen.findByText("Batch memory-manual: 2 imported · 1 skipped (already present) · 0 failed")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(state.refresh).toHaveBeenCalled();
  });

  it("surfaces an ApiError message on failure and keeps the dialog open", async () => {
    state.list = listResponse([]);
    mockedPost.mockRejectedValue(new ApiError(400, "item 0: content exceeds 4000 characters"));
    render(<AgentMemoryPanel agentId="ag-1" />);
    await openAddDialog();

    await userEvent.type(screen.getByLabelText("Memory entries to import"), "too big");
    await userEvent.click(screen.getByRole("button", { name: "Add 1 memory" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Import failed: item 0: content exceeds 4000 characters",
    );
    expect(screen.getByRole("dialog", { name: "Add memories" })).toBeInTheDocument();
    expect(state.refresh).not.toHaveBeenCalled();
  });

  it("disables the add button until there is at least one item, and Cancel closes", async () => {
    state.list = listResponse([]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    await openAddDialog();
    expect(screen.getByRole("button", { name: "Add 0 memories" })).toBeDisabled();
    await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("loads a JSON file and imports its items", async () => {
    state.list = listResponse([]);
    mockedPost.mockResolvedValue({ batch_id: "memory-notes", imported: 2, skipped: 0, failed: 0 });
    render(<AgentMemoryPanel agentId="ag-1" />);
    await openAddDialog();

    const file = new File(['["alpha", "beta"]'], "notes.json", { type: "application/json" });
    await userEvent.upload(screen.getByLabelText("Memory file"), file);

    expect(await screen.findByText(/Loaded 2 items from notes.json/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Add 2 memories" }));
    await waitFor(() =>
      expect(mockedPost).toHaveBeenCalledWith("/agents/ag-1/memory/import", "tok", {
        batch_id: "memory-notes",
        items: [
          { content: "alpha", tags: ["migrated"] },
          { content: "beta", tags: ["migrated"] },
        ],
      }),
    );
  });

  it("reports a file it cannot parse", async () => {
    state.list = listResponse([]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    await openAddDialog();
    const file = new File(["{not json"], "bad.json", { type: "application/json" });
    await userEvent.upload(screen.getByLabelText("Memory file"), file);
    expect(await screen.findByRole("alert")).toHaveTextContent("bad.json: Could not parse JSON file.");
  });
});
