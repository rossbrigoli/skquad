"use client";

// S-416: the date-range button in the dashboard header (Dashboard board).
// The button shows the chosen range ("1 – 31 Dec 2026"); it opens a small
// popover with the presets and, for "Custom range", two date fields.
// Replaces the S-399 select inside the Cost card.

import { useEffect, useId, useRef, useState } from "react";
import { IconCalendar, IconChevronDown } from "./icons";
import { COST_RANGE_PRESETS, costRangeFor, formatCostRange, type CostRangePreset } from "../lib/dashboard";

export type DateRange = { readonly preset: CostRangePreset; readonly from: string; readonly to: string };

// rangeIsValid: a custom range needs both ends, start on or before end.
export function rangeIsValid(range: DateRange): boolean {
  return Boolean(range.from && range.to && range.from <= range.to);
}

export function DateRangePicker({
  range,
  onChange,
  label = "Date range",
}: {
  readonly range: DateRange;
  readonly onChange: (range: DateRange) => void;
  readonly label?: string;
}) {
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement>(null);
  const popoverId = useId();

  useEffect(() => {
    if (!open) return undefined;
    const onPointer = (e: MouseEvent) => {
      if (!rootRef.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onPointer);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onPointer);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const valid = rangeIsValid(range);
  const text = valid ? formatCostRange(range.from, range.to) : "Pick a range";

  const pick = (preset: CostRangePreset) => {
    if (preset === "custom") {
      onChange({ ...range, preset });
      return;
    }
    onChange({ preset, ...costRangeFor(preset, new Date()) });
    setOpen(false);
  };

  return (
    <div className="range-picker" ref={rootRef}>
      <button
        type="button"
        className="btn range-picker-button"
        aria-label={`${label}: ${text}`}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? popoverId : undefined}
        onClick={() => setOpen((v) => !v)}
      >
        <IconCalendar />
        <span>{text}</span>
        <span className="range-picker-chevron">
          <IconChevronDown />
        </span>
      </button>
      {open ? (
        <div id={popoverId} className="range-picker-popover" role="dialog" aria-label={label}>
          <div className="range-picker-presets">
            {COST_RANGE_PRESETS.map((p) => (
              <button
                key={p.id}
                type="button"
                className={range.preset === p.id ? "range-picker-preset active" : "range-picker-preset"}
                aria-pressed={range.preset === p.id}
                onClick={() => pick(p.id)}
              >
                {p.label}
              </button>
            ))}
          </div>
          {range.preset === "custom" ? (
            <div className="range-picker-custom">
              <label className="field">
                <span>From</span>
                <input
                  type="date"
                  value={range.from}
                  max={range.to || undefined}
                  onChange={(e) => onChange({ ...range, from: e.target.value })}
                />
              </label>
              <label className="field">
                <span>To</span>
                <input
                  type="date"
                  value={range.to}
                  min={range.from || undefined}
                  onChange={(e) => onChange({ ...range, to: e.target.value })}
                />
              </label>
              {valid ? null : <span className="field-error">Pick a start on or before the end.</span>}
            </div>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
