// S-398: the revisions list renders the saver's display name and never
// the raw user id or the content hash.
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { PromptRevisionsPanel } from "./PromptRevisionsPanel";

const USER_ID = "48da5ca3-5651-4c1e-9d55-0a1b2c3d4e5f";
const SHA = "9f2c1e0d8b7a69584736251403f2e1d0c9b8a7968574635241302f1e0d9c8b7a";

vi.mock("../lib/useApi", () => ({
  useApi: () => ({
    data: {
      revisions: [
        {
          id: "r1",
          scope: "agent",
          scope_id: "ag1",
          content: "be helpful",
          tokens: 1234,
          sha256: SHA,
          saved_by: USER_ID,
          saved_by_display: "Ross",
          saved_at: new Date().toISOString(),
        },
        {
          id: "r2",
          scope: "agent",
          scope_id: "ag1",
          content: "older",
          tokens: 10,
          sha256: SHA,
          saved_by: USER_ID,
          saved_at: new Date().toISOString(),
        },
      ],
    },
    loading: false,
    error: "",
    refresh: vi.fn(),
  }),
}));

describe("PromptRevisionsPanel", () => {
  it("shows who saved a revision by name, without ids or hashes", () => {
    const { container } = render(<PromptRevisionsPanel scope="agent" scopeId="ag1" onRestore={vi.fn()} />);
    expect(screen.getByText(/by Ross/)).toBeInTheDocument();
    expect(container.textContent).not.toContain(USER_ID);
    expect(container.textContent).not.toContain(SHA.slice(0, 12));
    expect(screen.getByText("1,234 tokens", { exact: false })).toBeInTheDocument();
  });

  it("restores the revision content through a secondary button", async () => {
    const onRestore = vi.fn();
    render(<PromptRevisionsPanel scope="agent" scopeId="ag1" onRestore={onRestore} />);
    const [restore] = screen.getAllByRole("button", { name: "Restore" });
    expect(restore).not.toHaveClass("btn-primary");
    await userEvent.setup().click(restore);
    expect(onRestore).toHaveBeenCalledWith("be helpful", expect.objectContaining({ id: "r1" }));
  });
});
