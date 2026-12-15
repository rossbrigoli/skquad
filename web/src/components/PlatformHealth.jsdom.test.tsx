import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { AttentionTile, PlatformService } from "../lib/dashboardHealth";
import { NeedsAttention, PlatformServices } from "./PlatformHealth";

const blocked: AttentionTile = { id: "blocked", label: "Blocked tasks", count: 0, href: "/squads", tone: "bad" };
const access: AttentionTile = { id: "access", label: "Access requests", count: 0, href: "/settings", tone: "warn" };

describe("Dashboard health disclosures", () => {
  it("keeps clear checks compact and reveals newly flagged categories on refresh", async () => {
    const { rerender } = render(<NeedsAttention tiles={[blocked, access]} />);
    const details = () => screen.getByText("Needs attention").closest("details");
    expect(details()).not.toHaveAttribute("open");
    expect(screen.getByText("No open alerts")).toBeInTheDocument();
    await userEvent.click(screen.getByText("Needs attention"));
    expect(screen.getByRole("link", { name: "Blocked tasks: 0" })).toHaveAttribute("href", "/squads");
    await userEvent.click(screen.getByText("Needs attention"));
    const waiting = { ...access, count: 2 };
    rerender(<NeedsAttention tiles={[blocked, waiting]} />);
    expect(details()).toHaveAttribute("open");
    expect(screen.getAllByRole("link")[0]).toHaveAccessibleName("Access requests: 2");
    await userEvent.click(screen.getByText("Needs attention"));
    rerender(<NeedsAttention tiles={[blocked, waiting]} />);
    expect(details()).not.toHaveAttribute("open");
    rerender(<NeedsAttention tiles={[{ ...blocked, count: 1 }, waiting]} />);
    expect(details()).toHaveAttribute("open");
  });

  it("avoids an all-clear message when a check is unavailable", () => {
    render(<NeedsAttention tiles={[blocked]} checksIncomplete />);
    expect(screen.getByText("Some checks unavailable")).toBeInTheDocument();
    expect(screen.queryByText("No open alerts")).not.toBeInTheDocument();
  });

  it("keeps the full version, service uptime and recent restart count separate", async () => {
    const service: PlatformService = {
      id: "control-plane", status: "healthy", version: "local-reporting-a5e9119", copies_ready: 1, copies_desired: 1,
      up_since: "2026-12-14T08:00:00Z", last_restart_at: "2026-12-14T11:45:00Z", restarts: 3,
    };
    render(<PlatformServices services={[service]} now={Date.parse("2026-12-14T12:00:00Z")} />);
    expect(screen.getByText("Uptime")).toBeInTheDocument();
    expect(screen.getByText("local-reporting-a5e9119")).toBeInTheDocument();
    expect(screen.getByText("3 restarts").closest("td")).toHaveTextContent("4 h");
    await userEvent.click(screen.getByText("Platform services"));
    expect(screen.getByText("1 of 1 healthy").closest("details")).not.toHaveAttribute("open");
  });
});
