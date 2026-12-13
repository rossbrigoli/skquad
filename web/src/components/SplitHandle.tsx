"use client";

// S-398: the vertical drag handle between the agent chat and the sub-agent
// thread panel. Drag with the pointer, or focus it and use the arrow keys
// (Left widens the panel, Right narrows it, Home and End jump to the
// limits). The parent owns the width; onCommit fires when a drag or key
// press ends, so the parent can remember the width.

import { useRef, useState, type RefObject } from "react";
import { clampSideWidth, SIDE_PANEL_MIN } from "../lib/agentView";

const KEY_STEP = 24;

export function SplitHandle({
  width,
  containerRef,
  onChange,
  onCommit,
  label,
}: {
  readonly width: number;
  readonly containerRef: RefObject<HTMLElement | null>;
  readonly onChange: (width: number) => void;
  readonly onCommit: (width: number) => void;
  readonly label: string;
}) {
  const [dragging, setDragging] = useState(false);
  const latest = useRef(width);
  const containerWidth = () => containerRef.current?.getBoundingClientRect().width ?? 0;

  const set = (next: number) => {
    const clamped = clampSideWidth(next, containerWidth());
    latest.current = clamped;
    onChange(clamped);
    return clamped;
  };

  // Sonar S6819/S6845/S6847 are false positives here: this is the WAI-ARIA
  // APG "window splitter" pattern, where a focusable separator carrying
  // aria-valuenow is an interactive widget. <hr> (the rule's suggestion)
  // cannot take focus or report a value, so the role stays.
  return (
    <div // NOSONAR: focusable separator (APG window splitter), see above
      role="separator"
      aria-orientation="vertical"
      aria-label={label}
      aria-valuemin={SIDE_PANEL_MIN}
      aria-valuemax={Math.max(SIDE_PANEL_MIN, clampSideWidth(Number.MAX_SAFE_INTEGER, containerWidth()))}
      aria-valuenow={width}
      tabIndex={0} // NOSONAR: the splitter is keyboard-operable (arrows, Home, End)
      className={dragging ? "split-handle is-dragging" : "split-handle"}
      onPointerDown={(e) => {
        if (e.button !== 0) return;
        e.preventDefault();
        e.currentTarget.setPointerCapture?.(e.pointerId);
        setDragging(true);
      }}
      onPointerMove={(e) => {
        if (!dragging) return;
        const rect = containerRef.current?.getBoundingClientRect();
        if (!rect) return;
        set(rect.right - e.clientX);
      }}
      onPointerUp={(e) => {
        if (!dragging) return;
        e.currentTarget.releasePointerCapture?.(e.pointerId);
        setDragging(false);
        onCommit(latest.current);
      }}
      onPointerCancel={() => setDragging(false)}
      onKeyDown={(e) => {
        let next: number | null = null;
        if (e.key === "ArrowLeft") next = width + KEY_STEP;
        else if (e.key === "ArrowRight") next = width - KEY_STEP;
        else if (e.key === "Home") next = Number.MAX_SAFE_INTEGER;
        else if (e.key === "End") next = SIDE_PANEL_MIN;
        if (next === null) return;
        e.preventDefault();
        onCommit(set(next));
      }}
    >
      <span className="split-handle-grip" aria-hidden="true" />
    </div>
  );
}
