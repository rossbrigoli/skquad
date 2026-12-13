// S-416: the Daily usage chart's series and metric controls are small
// segmented controls (Dashboard board): one pressed button per group.
// Replaces the S-195/S-201 sliding-switch tests.
import { describe, expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { ModeToggle, SourceToggle } from "./ChartToggles";

describe("SourceToggle", () => {
  it("renders Squads and Agents as a labelled group with one pressed option", () => {
    const html = renderToStaticMarkup(<SourceToggle source="squads" onChange={() => undefined} />);
    expect(html).toContain('role="group"');
    expect(html).toContain('aria-label="Chart series"');
    expect(html).toContain('class="segmented segmented-sm"');
    expect(html).toContain('<button type="button" class="segmented-btn active" aria-pressed="true">Squads</button>');
    expect(html).toContain('<button type="button" class="segmented-btn" aria-pressed="false">Agents</button>');
  });
});

describe("ModeToggle", () => {
  it("labels the metric options Tokens and Cost", () => {
    const html = renderToStaticMarkup(<ModeToggle mode="cost" onChange={() => undefined} />);
    expect(html).toContain('aria-label="Chart metric"');
    expect(html).toContain('<button type="button" class="segmented-btn" aria-pressed="false">Tokens</button>');
    expect(html).toContain('<button type="button" class="segmented-btn active" aria-pressed="true">Cost</button>');
    expect(html.match(/aria-pressed="true"/g)).toHaveLength(1);
  });
});
