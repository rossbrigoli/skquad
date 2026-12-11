// S-355: jsdom behaviour tests for AgentMemoryPanel. Covers: list
// states (loading/empty/error), truthful entry labelling, textarea
// import success (payload + result feedback + refresh), ApiError
// failure note, validation-gated button, and file upload parsing.
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const state = vi.hoisted(() => ({
  list: null as unknown,
  loading: false,
  error: "",
  refresh: vi.fn(),
}));

vi.mock("../lib/auth", () => ({
  useAuth: () => ({ token: "tok", mode: "token" }),
}));

vi.mock("../lib/useApi", () => ({
  useApi: () => ({
    data: state.list,
    loading: state.loading,
    error: state.error,
    refresh: state.refresh,
  }),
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
  return { apiPost: vi.fn(), ApiError };
});

import { apiPost, ApiError } from "../lib/api";
import { AgentMemoryPanel } from "./AgentMemoryPanel";
import type { AgentMemoryEntry, MemoryListResponse } from "../lib/agentMemory";

const mockedPost = vi.mocked(apiPost);

function entry(overrides: Partial<AgentMemoryEntry> = {}): AgentMemoryEntry {
  return {
    id: "mem-1",
    agent_id: "ag-1",
    content: "Ross prefers Adelaide timezones",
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
  mockedPost.mockReset();
});

describe("stored memory list", () => {
  it("shows the empty state when nothing is stored", () => {
    state.list = listResponse([]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.getByText(/No memories stored yet/)).toBeInTheDocument();
  });

  it("shows the error state when the list call failed", () => {
    state.error = "403 forbidden";
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.getByText(/Memory unavailable: 403 forbidden/)).toBeInTheDocument();
  });

  it("labels entries truthfully by provenance, trust, review, and tags", () => {
    state.list = listResponse([
      entry(),
      entry({
        id: "mem-2",
        content: "archived transcript…",
        trust_level: "raw_model_output",
        provenance: "chat_reset",
        review_status: "pending_review",
      }),
    ]);
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.getAllByTestId("memory-entry")).toHaveLength(2);
    expect(screen.getByText("owner import")).toBeInTheDocument();
    expect(screen.getByText("chat reset archive")).toBeInTheDocument();
    expect(screen.getByText("trust: raw_model_output")).toBeInTheDocument();
    expect(screen.getByText("review: pending_review")).toBeInTheDocument();
    expect(screen.getByText("Ross prefers Adelaide timezones")).toBeInTheDocument();
  });
});

describe("import flow", () => {
  it("imports textarea entries and reports the server summary", async () => {
    state.list = listResponse([]);
    mockedPost.mockResolvedValue({ batch_id: "memory-manual", imported: 2, skipped: 1, failed: 0 });
    render(<AgentMemoryPanel agentId="ag-1" />);

    await userEvent.type(
      screen.getByLabelText("Memory entries to import"),
      "first memory{enter}{enter}second memory",
    );
    await userEvent.click(screen.getByRole("button", { name: /Import 2 items/ }));

    await waitFor(() => expect(mockedPost).toHaveBeenCalledTimes(1));
    expect(mockedPost).toHaveBeenCalledWith("/agents/ag-1/memory/import", "tok", {
      batch_id: "memory-manual",
      items: [
        { content: "first memory", tags: ["migrated"] },
        { content: "second memory", tags: ["migrated"] },
      ],
    });
    expect(await screen.findByText("Batch memory-manual: 2 imported · 1 skipped (already present) · 0 failed")).toBeInTheDocument();
    expect(state.refresh).toHaveBeenCalled();
  });

  it("surfaces an ApiError message on failure", async () => {
    mockedPost.mockRejectedValue(new ApiError(400, "item 0: content exceeds 4000 characters"));
    render(<AgentMemoryPanel agentId="ag-1" />);

    await userEvent.type(screen.getByLabelText("Memory entries to import"), "too big");
    await userEvent.click(screen.getByRole("button", { name: /Import 1 item/ }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Import failed: item 0: content exceeds 4000 characters",
    );
    expect(state.refresh).not.toHaveBeenCalled();
  });

  it("disables the button until there is at least one item", () => {
    render(<AgentMemoryPanel agentId="ag-1" />);
    expect(screen.getByRole("button", { name: /Import 0 items/ })).toBeDisabled();
  });

  it("loads a JSON file and imports its items", async () => {
    mockedPost.mockResolvedValue({ batch_id: "memory-notes", imported: 2, skipped: 0, failed: 0 });
    render(<AgentMemoryPanel agentId="ag-1" />);

    const file = new File(['["alpha", "beta"]'], "notes.json", { type: "application/json" });
    await userEvent.upload(screen.getByLabelText("Upload file"), file);

    expect(await screen.findByText(/Loaded 2 items from notes.json/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /Import 2 items/ }));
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
});
