import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { TokenMeter } from "./TokenMeter";

const usage = { tokens: 1234, softWarn: 4500, hardCap: 7500 };

function helpButton() {
  return screen.getByRole("button", { name: "About token usage" });
}

describe("TokenMeter", () => {
  it("shows formatted usage and keeps the native meter without a warning marker", () => {
    const { container } = render(<TokenMeter {...usage} />);
    expect(container).toHaveTextContent(/Token usage/i);
    expect(container).toHaveTextContent(/1,234\s*\/\s*7,500/);
    const meter = screen.getByRole("meter");
    expect(meter).toHaveAttribute("value", "1234");
    expect(meter).toHaveAttribute("max", "7500");
    expect(container.querySelector(".token-meter-soft-mark")).toBeNull();
  });

  it("reports remaining and excess tokens and hides stale warnings during validation", () => {
    const { rerender } = render(<TokenMeter {...usage} tokens={7499} />);
    expect(screen.getByText(/1 token left/)).toBeInTheDocument();
    rerender(<TokenMeter {...usage} tokens={7500} />);
    expect(screen.getByText("Limit reached")).toBeInTheDocument();
    rerender(<TokenMeter {...usage} tokens={7501} />);
    expect(screen.getByText("Over the limit by 1 token")).toBeInTheDocument();
    expect(screen.getByRole("meter")).toHaveAttribute("aria-valuetext", "7,501 of 7,500 tokens");
    rerender(<TokenMeter {...usage} tokens={7501} levelOverride="checking" />);
    expect(screen.queryByText(/Over the limit/)).not.toBeInTheDocument();
    expect(screen.getByRole("meter")).toHaveAttribute("aria-busy", "true");
  });

  it("explains the supplied warning and limit while hovering", async () => {
    const user = userEvent.setup();
    render(<TokenMeter {...usage} />);
    const button = helpButton();
    expect(button).toHaveAttribute("aria-expanded", "false");
    await user.hover(button);
    const help = screen.getByRole("tooltip");
    expect(button).toHaveAttribute("aria-describedby", help.id);
    expect(help).toHaveTextContent("4,500");
    expect(help).toHaveTextContent("7,500");
    await user.unhover(button);
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  });

  it("pins help on click and dismisses it on Escape or an outside click", async () => {
    const user = userEvent.setup();
    render(<TokenMeter {...usage} />);
    const button = helpButton();
    await user.click(button);
    await user.unhover(button);
    expect(screen.getByRole("tooltip")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    await user.click(button);
    expect(button).toHaveAttribute("aria-expanded", "true");
    await user.click(document.body);
    expect(button).toHaveAttribute("aria-expanded", "false");
  });

  it("toggles help on tap without submitting or clearing the prompt", async () => {
    const user = userEvent.setup();
    const submit = vi.fn();
    render(
      <form onSubmit={submit}>
        <textarea aria-label="Prompt" />
        <TokenMeter {...usage} />
      </form>,
    );
    const prompt = screen.getByRole("textbox", { name: "Prompt" });
    await user.type(prompt, "Review the changes");
    const button = helpButton();
    expect(button).toHaveAttribute("type", "button");
    await user.pointer({ keys: "[TouchA]", target: button });
    expect(button).toHaveAttribute("aria-expanded", "true");
    await user.pointer({ keys: "[TouchA]", target: button });
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(submit).not.toHaveBeenCalled();
    expect(prompt).toHaveValue("Review the changes");
  });
});
