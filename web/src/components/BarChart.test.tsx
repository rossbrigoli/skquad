// S-190: BarChart renders the ChartModel as stacked SVG bars with a
// legend; empty models render the empty-state message. Static-markup
// render per the repo's node-environment test philosophy.
import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { BarChart } from "./BarChart";
import { buildStackedChart, type UsageSeries } from "../lib/usage";

const days = ["2026-09-30", "2026-10-01", "2026-10-02"];

function series(id: string, name: string, values: Record<string, number>): UsageSeries {
  return {
    id,
    name,
    points: days.map((day) => ({
      day,
      input_tokens: values[day] ?? 0,
      output_tokens: 0,
      tokens: values[day] ?? 0,
      cost: (values[day] ?? 0) / 1000,
    })),
  };
}

const identity = (n: number) => String(n);

describe("BarChart", () => {
  it("spaces out the labels on a compact plot without dropping daily data", () => {
    const week = Array.from({ length: 7 }, (_, i) => `2026-10-0${i + 1}`);
    const model = buildStackedChart(week, [series("a", "Alpha", { "2026-10-02": 30 })], "tokens");
    const html = renderToStaticMarkup(createElement(BarChart, { model, formatValue: identity, maxDayLabels: 4 }));
    expect(html).toContain("2026-10-02 · Alpha: 30");
    expect(html.match(/class="chart-xlabel">\d+ Oct/g)).toHaveLength(3);
    expect(html).not.toContain(">7 Oct<");
  });

  it("renders one svg with stacked rects and legend entries", () => {
    const model = buildStackedChart(days, [
      series("a", "Alpha", { "2026-10-01": 30 }),
      series("b", "Beta", { "2026-10-01": 20, "2026-10-02": 5 }),
    ], "tokens");
    const html = renderToStaticMarkup(createElement(BarChart, { model, formatValue: identity }));
    expect(html).toContain("<svg");
    // 3 segments total: Alpha×1, Beta×2.
    expect((html.match(/<rect/g) ?? []).length).toBe(3);
    expect(html).toContain("Alpha");
    expect(html).toContain("Beta");
    expect(html).toContain("chart-legend");
  });

  it("renders the empty state when there is no data", () => {
    const model = buildStackedChart(days, [series("a", "Alpha", {})], "tokens");
    const html = renderToStaticMarkup(createElement(BarChart, { model, formatValue: identity }));
    expect(html).toContain("No usage recorded");
    expect(html).not.toContain("<svg");
  });

  it("includes DD-MMM day labels (S-201) and tooltip titles", () => {
    const model = buildStackedChart(days, [series("a", "Alpha", { "2026-10-01": 30 })], "tokens");
    const html = renderToStaticMarkup(createElement(BarChart, { model, formatValue: identity }));
    // Axis labels are HTML now (fixed page-text size), formatted DD-MMM.
    expect(html).toContain("chart-xlabel");
    expect(html).toContain("1 Oct");
    expect(html).toContain("2026-10-01 · Alpha: 30");
  });

  it("S-399: fills use theme tokens, the legend shows totals, idle series are listed", () => {
    const model = buildStackedChart(days, [
      series("a", "Alpha", { "2026-10-01": 30, "2026-10-02": 10 }),
      series("q", "Quiet", {}),
    ], "tokens");
    const html = renderToStaticMarkup(createElement(BarChart, { model, formatValue: identity }));
    expect(html).toContain("fill:var(--series-1)");
    expect(html).toMatch(/Alpha<span class="chart-legend-total">40<\/span>/);
    expect(html).toContain("No usage in this window: Quiet");
  });

  it("S-399: the empty state still names the idle series", () => {
    const model = buildStackedChart(days, [series("a", "Alpha", {}), series("b", "Beta", {})], "tokens");
    const html = renderToStaticMarkup(createElement(BarChart, { model, formatValue: identity }));
    expect(html).toContain("No usage recorded");
    expect(html).toContain("Alpha, Beta");
  });

  it("S-399: the Other segment's tooltip lists each folded series", () => {
    const many = Array.from({ length: 9 }, (_, i) => series(`s${i}`, `S${i}`, { "2026-10-01": (i + 1) * 10 }));
    const model = buildStackedChart(days, many, "tokens");
    const html = renderToStaticMarkup(createElement(BarChart, { model, formatValue: identity }));
    expect(html).toContain("fill:var(--series-other)");
    expect(html).toContain("2026-10-01 · Other (2): 30\n  S0: 10\n  S1: 20");
    expect(html).toContain('title="S0, S1"');
  });

  it("S-400: the side layout lists every series beside the chart, idle ones with a dash", () => {
    const model = buildStackedChart(days, [
      series("a", "Alpha", { "2026-10-01": 30 }),
      series("b", "Beta", { "2026-10-01": 50 }),
      series("q", "Quiet", {}),
    ], "tokens");
    const html = renderToStaticMarkup(createElement(BarChart, { model, formatValue: identity, legend: "side" }));
    expect(html).toContain("chart-with-list");
    expect(html).not.toContain('class="chart-legend"');
    expect(html).not.toContain("No usage in this window");
    const list = html.slice(html.indexOf("chart-series-list"));
    expect(list.indexOf("Beta")).toBeLessThan(list.indexOf("Alpha"));
    expect(list).toMatch(/Quiet<\/span><span class="chart-series-share"><\/span><span class="chart-series-total">—/);
    expect(list).toContain('class="is-idle"');
    // S-416: each row carries its share of the window total.
    expect(list).toMatch(/Beta<\/span><span class="chart-series-share">63%/);
    expect(list).toMatch(/Alpha<\/span><span class="chart-series-share">38%/);
  });

  it("S-416: the side list can carry a head row", () => {
    const model = buildStackedChart(days, [series("a", "Alpha", { "2026-10-01": 30 })], "tokens");
    const html = renderToStaticMarkup(
      createElement(BarChart, { model, formatValue: identity, legend: "side", listHead: { title: "All 1 model", note: "30 days" } }),
    );
    expect(html).toContain('<div class="chart-series-head"><span>All 1 model</span><span>30 days</span></div>');
    expect(html).toContain("chart-with-list-side");
  });
});

