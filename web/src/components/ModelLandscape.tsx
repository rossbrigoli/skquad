"use client";

// S-401 — model landscape: every active model as a dot, context window
// across (log), output price per 1M up (log), dot area = agents bound,
// colour = provider. Free models sit on a band under the price axis. The
// per-provider model tables below the chart are its table view.

import { useEffect, useRef, useState } from "react";
import {
  dotRadius,
  formatPerMillion,
  formatPriceTick,
  formatTokens,
  logPosition,
  type Landscape,
  type LandscapePoint,
} from "../lib/modelLandscape";

const HEIGHT = 280;
const PAD = { top: 22, right: 24, bottom: 28, left: 52 };
const FREE_BAND = 28;
const MAX_LABELS = 8;

type Placed = LandscapePoint & { cx: number; cy: number; r: number };

type LabelBox = { id: string; x: number; y: number; w: number; text: string };

// placeLabels gives the most-used models a direct label right of the dot
// (left when it would run off the plot), skipping any label that would
// collide with one already placed; the rest are named on hover.
function placeLabels(points: Placed[], width: number): LabelBox[] {
  const boxes: LabelBox[] = [];
  const ranked = [...points].sort(
    (a, b) => b.agents - a.agents || a.name.localeCompare(b.name),
  );
  for (const p of ranked) {
    if (boxes.length >= MAX_LABELS) break;
    const text = p.name;
    const w = Math.min(160, text.length * 6.4);
    let x = p.cx + p.r + 4;
    if (x + w > width - 4) x = p.cx - p.r - 4 - w;
    const y = p.cy;
    const hits = boxes.some(
      (b) => Math.abs(b.y - y) < 13 && x < b.x + b.w + 4 && b.x < x + w + 4,
    );
    const onDot = points.some(
      (o) =>
        o.id !== p.id &&
        o.cx + o.r > x &&
        o.cx - o.r < x + w &&
        Math.abs(o.cy - y) < o.r + 6,
    );
    if (!hits && !onDot) boxes.push({ id: p.id, x, y, w, text });
  }
  return boxes;
}

// spreadCoincident sets models with the same context window and price
// (same pixel) side by side, centred on the true position, so no dot
// hides another.
function spreadCoincident(points: Placed[]): Placed[] {
  const groups = new Map<string, Placed[]>();
  for (const p of points) {
    const key = `${Math.round(p.cx)}:${Math.round(p.cy)}`;
    const g = groups.get(key);
    if (g) g.push(p);
    else groups.set(key, [p]);
  }
  const out: Placed[] = [];
  for (const g of groups.values()) {
    if (g.length === 1) {
      out.push(g[0]);
      continue;
    }
    const step = Math.max(...g.map((p) => p.r)) * 2 + 2;
    g.forEach((p, i) =>
      out.push({ ...p, cx: p.cx + (i - (g.length - 1) / 2) * step }),
    );
  }
  return out;
}

export function ModelLandscape({
  landscape,
}: {
  readonly landscape: Landscape;
}) {
  const frameRef = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(720);
  const [hover, setHover] = useState<Placed | null>(null);

  useEffect(() => {
    const el = frameRef.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver((entries) => {
      const w = Math.round(entries[0]?.contentRect.width ?? 0);
      if (w > 0) setWidth(w);
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  const { points, xDomain, yDomain, xTicks, yTicks, legend, unplotted } =
    landscape;
  const hasFree = points.some((p) => p.free);
  const plotW = Math.max(120, width - PAD.left - PAD.right);
  const plotH = HEIGHT - PAD.top - PAD.bottom - (hasFree ? FREE_BAND : 0);
  const xFor = (v: number) => PAD.left + logPosition(v, xDomain) * plotW;
  const yFor = (v: number) => PAD.top + (1 - logPosition(v, yDomain)) * plotH;
  const freeY = PAD.top + plotH + FREE_BAND / 2 + 4;

  // Larger dots first so small ones stay on top and hoverable.
  const placed: Placed[] = spreadCoincident(
    points.map((p) => ({
      ...p,
      cx: xFor(p.context),
      cy: p.free ? freeY : yFor(p.output),
      r: dotRadius(p.agents),
    })),
  ).sort((a, b) => b.r - a.r);
  const labels = placeLabels(placed, width);

  if (points.length === 0) {
    return (
      <div className="chart-empty">
        No model has both a context window and an output price yet.
        {unplotted.length > 0 ? (
          <span className="chart-idle">{unplotted.join(", ")}</span>
        ) : null}
      </div>
    );
  }

  return (
    <div className="landscape">
      <div
        className="landscape-frame"
        ref={frameRef}
        style={{ height: HEIGHT }}
      >
        <svg
          width={width}
          height={HEIGHT}
          className="landscape-svg"
          role="img"
          aria-label="Model landscape"
        >
          <title>
            Output price per million tokens against context window, one dot per
            model
          </title>
          <text
            x={0}
            y={4}
            className="landscape-tick"
            dominantBaseline="middle"
          >
            Output / 1M
          </text>
          {yTicks.map((t) => (
            <g key={`y${t}`}>
              <line
                x1={PAD.left}
                x2={PAD.left + plotW}
                y1={yFor(t)}
                y2={yFor(t)}
                className="landscape-grid"
              />
              <text
                x={PAD.left - 8}
                y={yFor(t)}
                className="landscape-tick"
                textAnchor="end"
                dominantBaseline="middle"
              >
                {formatPriceTick(t)}
              </text>
            </g>
          ))}
          {xTicks.map((t) => (
            <g key={`x${t}`}>
              <line
                x1={xFor(t)}
                x2={xFor(t)}
                y1={PAD.top}
                y2={HEIGHT - PAD.bottom}
                className="landscape-grid"
              />
              <text
                x={xFor(t)}
                y={HEIGHT - PAD.bottom + 16}
                className="landscape-tick"
                textAnchor="middle"
              >
                {formatTokens(t)}
              </text>
            </g>
          ))}
          {hasFree ? (
            <g>
              <line
                x1={PAD.left}
                x2={PAD.left + plotW}
                y1={PAD.top + plotH + 8}
                y2={PAD.top + plotH + 8}
                className="landscape-axis"
              />
              <text
                x={PAD.left - 8}
                y={freeY}
                className="landscape-tick"
                textAnchor="end"
                dominantBaseline="middle"
              >
                Free
              </text>
            </g>
          ) : null}
          {placed.map((p) => (
            <circle
              key={p.id}
              cx={p.cx}
              cy={p.cy}
              r={p.r}
              className={
                hover?.id === p.id ? "landscape-dot is-active" : "landscape-dot"
              }
              style={{ fill: p.color }}
              tabIndex={0}
              aria-label={`${p.name}, ${p.providerName}: ${formatTokens(p.context)} context, ${formatPerMillion(p.output)} output per 1M, ${p.agents} agents`}
              onMouseEnter={() => setHover(p)}
              onMouseLeave={() => setHover(null)}
              onFocus={() => setHover(p)}
              onBlur={() => setHover(null)}
            />
          ))}
          {labels.map((l) => (
            <text
              key={`l${l.id}`}
              x={l.x}
              y={l.y}
              className="landscape-label"
              dominantBaseline="middle"
            >
              {l.text}
            </text>
          ))}
        </svg>
        {hover ? (
          <div
            className="landscape-tooltip"
            role="status"
            style={{
              left: Math.min(Math.max(8, hover.cx + 14), width - 232),
              top: Math.max(4, hover.cy - 12),
            }}
          >
            <strong>{hover.name}</strong>
            <span className="landscape-tooltip-provider">
              <span
                className="chart-swatch"
                style={{ background: hover.color }}
              />
              {hover.providerName}
            </span>
            <dl>
              <dt>Context window</dt>
              <dd>{formatTokens(hover.context)} tokens</dd>
              <dt>Input / 1M</dt>
              <dd>{formatPerMillion(hover.input)}</dd>
              <dt>Output / 1M</dt>
              <dd>{formatPerMillion(hover.output)}</dd>
              <dt>Used by</dt>
              <dd>{hover.usedBy}</dd>
            </dl>
          </div>
        ) : null}
      </div>
      <div className="landscape-foot">
        <span className="landscape-axis-name">Context window (tokens) →</span>
        <ul className="chart-legend landscape-legend" aria-label="Providers">
          {legend.map((entry) => (
            <li key={entry.id} className="chart-legend-item">
              <span
                className="chart-swatch"
                style={{ background: entry.color }}
              />
              {entry.name}
              <span className="chart-legend-total">{entry.count}</span>
            </li>
          ))}
          <li className="chart-legend-item landscape-size-key">
            <svg width="38" height="16" aria-hidden="true">
              <circle cx="6" cy="8" r="4" className="landscape-key-dot" />
              <circle cx="24" cy="8" r="7.5" className="landscape-key-dot" />
            </svg>
            Dot size = agents using it
          </li>
        </ul>
      </div>
      {unplotted.length > 0 ? (
        <div className="chart-idle">
          Not plotted (no context window or output price):{" "}
          {unplotted.join(", ")}
        </div>
      ) : null}
    </div>
  );
}
