import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import SquadAgentsPage from "./page";

vi.mock("next/navigation", () => ({ useParams: () => ({ id: "s1" }) }));
vi.mock("next/link", () => ({
  default: ({ href, children }: { href: string; children: React.ReactNode }) => <a href={href}>{children}</a>,
}));
vi.mock("../../../../components/SquadAgentCreation", () => ({ SquadAgentCreation: () => null }));
vi.mock("../../../../lib/useApi", () => ({
  useApi: (path: string) => ({
    data: path === "/models/me" ? [] : [
      { id: "a1", name: "coder", status: "idle", browser: { state: "online" } },
      { id: "a2", name: "reviewer", status: "busy", ai_model_id: "private", identity_id: "i2" },
    ],
    refresh: vi.fn(),
  }),
}));

describe("SquadAgentsPage", () => {
  it("distinguishes missing setup from a model outside the viewer's grants", () => {
    render(<SquadAgentsPage />);
    const coder = screen.getByRole("link", { name: /coder/ });
    expect(coder).toHaveAttribute("href", "/squads/s1/agents/a1");
    expect(coder).toHaveTextContent("Idle");
    expect(coder).toHaveTextContent("Setup needed");
    expect(coder).toHaveTextContent("Browser online");
    const reviewer = screen.getByRole("link", { name: /reviewer/ });
    expect(reviewer).toHaveTextContent("Running");
    expect(reviewer).toHaveTextContent("Model assigned");
    expect(reviewer).not.toHaveTextContent("Setup needed");
  });
});
