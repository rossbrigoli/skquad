// S-398: the chat / sub-agent split handle: keyboard and pointer resizing,
// limits, and the commit callback the page uses to remember the width.
import { fireEvent, render, screen } from "@testing-library/react";
import { createRef, useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { SplitHandle } from "./SplitHandle";

function Harness({ onCommit }: { readonly onCommit: (w: number) => void }) {
  const ref = createRef<HTMLDivElement>();
  const [width, setWidth] = useState(480);
  return (
    <div ref={ref} data-testid="layout">
      <SplitHandle width={width} containerRef={ref} onChange={setWidth} onCommit={onCommit} label="Resize the panel" />
    </div>
  );
}

function setup() {
  const onCommit = vi.fn();
  render(<Harness onCommit={onCommit} />);
  const layout = screen.getByTestId("layout");
  layout.getBoundingClientRect = () =>
    ({ left: 0, right: 1200, width: 1200, top: 0, bottom: 800, height: 800, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect;
  return { onCommit, handle: screen.getByRole("separator", { name: "Resize the panel" }) };
}

describe("SplitHandle", () => {
  it("is a focusable vertical separator that reports its width", () => {
    const { handle } = setup();
    expect(handle).toHaveAttribute("aria-orientation", "vertical");
    expect(handle).toHaveAttribute("aria-valuenow", "480");
    expect(handle).toHaveAttribute("tabindex", "0");
  });

  it("resizes with the arrow keys and jumps to the limits with Home and End", () => {
    const { handle, onCommit } = setup();
    fireEvent.keyDown(handle, { key: "ArrowLeft" });
    expect(handle).toHaveAttribute("aria-valuenow", "504");
    fireEvent.keyDown(handle, { key: "ArrowRight" });
    fireEvent.keyDown(handle, { key: "ArrowRight" });
    expect(handle).toHaveAttribute("aria-valuenow", "456");
    fireEvent.keyDown(handle, { key: "Home" });
    expect(handle).toHaveAttribute("aria-valuenow", "820");
    fireEvent.keyDown(handle, { key: "End" });
    expect(handle).toHaveAttribute("aria-valuenow", "320");
    expect(onCommit).toHaveBeenLastCalledWith(320);
    fireEvent.keyDown(handle, { key: "a" });
    expect(onCommit).toHaveBeenCalledTimes(5);
  });

  it("follows the pointer while dragging and commits on release", () => {
    const { handle, onCommit } = setup();
    // Moving without pressing does nothing.
    fireEvent.pointerMove(handle, { clientX: 600 });
    expect(handle).toHaveAttribute("aria-valuenow", "480");
    fireEvent.pointerDown(handle, { button: 0, pointerId: 1 });
    expect(handle).toHaveClass("is-dragging");
    fireEvent.pointerMove(handle, { clientX: 600 });
    expect(handle).toHaveAttribute("aria-valuenow", "600");
    fireEvent.pointerMove(handle, { clientX: 1100 });
    expect(handle).toHaveAttribute("aria-valuenow", "320");
    fireEvent.pointerUp(handle, { pointerId: 1 });
    expect(handle).not.toHaveClass("is-dragging");
    expect(onCommit).toHaveBeenCalledWith(320);
  });

  it("ignores secondary buttons and stops on cancel", () => {
    const { handle, onCommit } = setup();
    fireEvent.pointerDown(handle, { button: 2, pointerId: 1 });
    expect(handle).not.toHaveClass("is-dragging");
    fireEvent.pointerDown(handle, { button: 0, pointerId: 1 });
    fireEvent.pointerCancel(handle);
    expect(handle).not.toHaveClass("is-dragging");
    fireEvent.pointerUp(handle, { pointerId: 1 });
    expect(onCommit).not.toHaveBeenCalled();
  });
});
