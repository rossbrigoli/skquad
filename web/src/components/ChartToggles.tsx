"use client";

// S-416: the Daily usage chart's two controls (series and metric), as the
// small segmented controls on the Dashboard board. They replace the S-195
// and S-201 sliding switches; each option is a pressed/unpressed button.

import type { ChartMode, ChartSource } from "../lib/usage";

type Option<T extends string> = { readonly id: T; readonly label: string };

export function SegmentedToggle<T extends string>({
  label,
  value,
  options,
  onChange,
}: {
  readonly label: string;
  readonly value: T;
  readonly options: readonly Option<T>[];
  readonly onChange: (value: T) => void;
}) {
  return (
    <div className="segmented segmented-sm" role="group" aria-label={label}>
      {options.map((o) => (
        <button
          key={o.id}
          type="button"
          className={o.id === value ? "segmented-btn active" : "segmented-btn"}
          aria-pressed={o.id === value}
          onClick={() => onChange(o.id)}
        >
          {o.label}
        </button>
      ))}
    </div>
  );
}

const SOURCES: readonly Option<ChartSource>[] = [
  { id: "squads", label: "Squads" },
  { id: "agents", label: "Agents" },
];

const MODES: readonly Option<ChartMode>[] = [
  { id: "tokens", label: "Tokens" },
  { id: "cost", label: "Cost" },
];

export function SourceToggle({ source, onChange }: { readonly source: ChartSource; readonly onChange: (source: ChartSource) => void }) {
  return <SegmentedToggle label="Chart series" value={source} options={SOURCES} onChange={onChange} />;
}

export function ModeToggle({ mode, onChange }: { readonly mode: ChartMode; readonly onChange: (mode: ChartMode) => void }) {
  return <SegmentedToggle label="Chart metric" value={mode} options={MODES} onChange={onChange} />;
}
