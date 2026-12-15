"use client";

// S-190: lightweight SVG stacked-bar histogram. No chart dependency —
// the repo ships no chart library, so the dashboard draws its own bars
// from the ChartModel built in lib/usage.ts.
//
// S-201: the axis labels used to live inside the SVG viewBox, which is
// stretched to the container width (preserveAspectRatio="none"), so the
// text scaled up with the chart and looked oversized next to the page's
// 11–13px type. The labels now render as HTML: the x-axis is a flex row
// of equal-width cells (one per day, aligned with the SVG columns) and the
// y-axis values are absolutely positioned over the plot. The SVG keeps a
// fixed pixel height so vertical viewBox units map 1:1 to CSS pixels.

//
// S-399: fills are theme tokens (var(--series-n)), so they are set through
// `style` (a presentation attribute does not resolve var()). A hairline of
// the card surface separates stacked segments. The legend carries each
// series' window total as a visible label, the "Other" tooltip names the
// series folded into it, and series with no usage are listed under the
// chart so every series in scope is accounted for.

import { formatDayLabel, type ChartModel, type ChartSegment } from "../lib/usage";

function segmentTitle(day: string, segment: ChartSegment, formatValue: (n: number) => string): string {
  const head = `${day} · ${segment.name}: ${formatValue(segment.value)}`;
  if (!segment.parts) return head;
  return [head, ...segment.parts.map((part) => `  ${part.name}: ${formatValue(part.value)}`)].join("\n");
}

const WIDTH = 760;
// PAD_TOP/PAD_BOTTOM leave room for the HTML y-axis labels that sit just
// below each gridline (vertical units map 1:1 to CSS px here).
const PAD_TOP = 14;
const PAD_BOTTOM = 18;

// SeriesList (S-400): every series beside the chart, largest first. Idle
// series keep their row with a hollow swatch and a dash. S-416: each row
// also shows its share of the window total (Costs board).
function SeriesList({ model, formatValue }: { readonly model: ChartModel; readonly formatValue: (n: number) => string }) {
  const sum = model.all.reduce((acc, entry) => acc + Math.max(0, entry.total), 0);
  return (
    <ol className="chart-series-list" aria-label="Series totals">
      {model.all.map((entry) => (
        <li key={entry.name} className={entry.total > 0 ? undefined : "is-idle"}>
          <span
            className="chart-swatch"
            style={entry.color ? { background: entry.color } : undefined}
            aria-hidden="true"
          />
          <span className="chart-series-name" title={entry.name}>
            {entry.name}
          </span>
          <span className="chart-series-share">{seriesShare(entry.total, sum)}</span>
          <span className="chart-series-total">{entry.total > 0 ? formatValue(entry.total) : "—"}</span>
        </li>
      ))}
    </ol>
  );
}

// seriesShare: "60%", "<1%" for a sliver, "" for an idle series.
function seriesShare(value: number, total: number): string {
  if (total <= 0 || value <= 0) return "";
  const pct = (value / total) * 100;
  return pct < 0.5 ? "<1%" : `${Math.round(pct)}%`;
}

export function BarChart({
  model,
  formatValue,
  height = 240,
  maxDayLabels,
  legend = "below",
  listHead,
}: {
  readonly model: ChartModel;
  readonly formatValue: (n: number) => string;
  readonly height?: number;
  /** Smaller plots need fewer date labels to leave room for each day. */
  readonly maxDayLabels?: number;
  /** "side": list every series beside the chart instead of a legend below it. */
  readonly legend?: "below" | "side";
  /** S-416: the side list's head row, e.g. "All 7 models" and "30 days". */
  readonly listHead?: { readonly title: string; readonly note?: string };
}) {
  if (legend === "side") {
    // One framed box: the plot, then the list behind a divider (Costs board).
    return (
      <div className="chart-with-list">
        <div className="chart-with-list-plot">
          <BarChart model={{ ...model, legend: [], idle: [] }} formatValue={formatValue} height={height} maxDayLabels={maxDayLabels} />
        </div>
        <div className="chart-with-list-side">
          {listHead ? (
            <div className="chart-series-head">
              <span>{listHead.title}</span>
              {listHead.note ? <span>{listHead.note}</span> : null}
            </div>
          ) : null}
          <SeriesList model={model} formatValue={formatValue} />
        </div>
      </div>
    );
  }
  const plotH = height - PAD_TOP - PAD_BOTTOM;
  const count = Math.max(model.columns.length, 1);
  const colW = WIDTH / count;
  const barW = Math.max(2, colW - 3);
  const max = model.maxTotal > 0 ? model.maxTotal : 1;
  const labelEvery = Math.max(1, Math.ceil(count / (maxDayLabels || 8)));
  // On a compact plot, omit the last tick if its label would extend past the axis.
  const lastLabel = count - (maxDayLabels ? labelEvery : 1);
  const yFor = (value: number) => PAD_TOP + plotH - (value / max) * plotH;

  if (!model.hasData) {
    return (
      <div className="chart-empty">
        No usage recorded in this window.
        {model.idle.length > 0 ? <span className="chart-idle">{model.idle.join(", ")}</span> : null}
      </div>
    );
  }

  return (
    <div className="chart-wrap">
      <div className="chart-frame" style={{ height }}>
        <svg
          viewBox={`0 0 ${WIDTH} ${height}`}
          preserveAspectRatio="none"
          className="chart-svg"
        >
          <title>Daily usage histogram</title>
          {[0, 0.5, 1].map((frac) => {
            const y = yFor(frac * max);
            return (
              <line key={frac} x1={0} y1={y} x2={WIDTH} y2={y} stroke="var(--line)" strokeWidth={1} />
            );
          })}
          {model.columns.map((column, i) => {
            const x = i * colW + (colW - barW) / 2;
            return (
              <g key={column.day}>
                {column.segments.map((segment) => (
                  <rect
                    key={`${column.day}-${segment.name}`}
                    x={x}
                    y={yFor(segment.offset + segment.value)}
                    width={barW}
                    height={Math.max(1, (segment.value / max) * plotH)}
                    style={{ fill: segment.color }}
                    stroke="var(--surface)"
                    strokeWidth={1}
                    vectorEffect="non-scaling-stroke"
                  >
                    <title>{segmentTitle(column.day, segment, formatValue)}</title>
                  </rect>
                ))}
              </g>
            );
          })}
        </svg>
        <div className="chart-yaxis" aria-hidden="true">
          {[1, 0.5, 0].map((frac) => (
            <span key={frac} className="chart-y-label" style={{ top: yFor(frac * max) + 3 }}>
              {formatValue(frac * max)}
            </span>
          ))}
        </div>
      </div>
      <div className="chart-xaxis" aria-hidden="true">
        {model.columns.map((column, i) => (
          <span key={column.day} className="chart-xlabel">
            {i % labelEvery === 0 && i <= lastLabel ? formatDayLabel(column.day) : ""}
          </span>
        ))}
      </div>
      {model.legend.length > 0 ? (
        <div className="chart-legend">
          {model.legend.map((entry) => (
            <span
              key={`${entry.name}-${entry.color}`}
              className="chart-legend-item"
              title={entry.members ? entry.members.join(", ") : undefined}
            >
              <span className="chart-swatch" style={{ background: entry.color }} />
              {entry.name}
              <span className="chart-legend-total">{formatValue(entry.total)}</span>
            </span>
          ))}
        </div>
      ) : null}
      {model.idle.length > 0 ? (
        <div className="chart-idle">
          No usage in this window: {model.idle.join(", ")}
        </div>
      ) : null}
    </div>
  );
}
