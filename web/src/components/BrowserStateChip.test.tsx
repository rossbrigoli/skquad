// S-375: the agent browser chip. Node-env static render, like AgentTiles.test.tsx.
import { describe, expect, it } from "vitest";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { BrowserStateChip } from "./BrowserStateChip";

describe("BrowserStateChip", () => {
  it("renders nothing without a browser", () => {
    expect(renderToStaticMarkup(createElement(BrowserStateChip, { browser: undefined }))).toBe("");
    expect(renderToStaticMarkup(createElement(BrowserStateChip, { browser: { state: "none" } }))).toBe("");
  });

  it("renders the state with its colour and reason", () => {
    const html = renderToStaticMarkup(createElement(BrowserStateChip, { browser: { state: "error", reason: "quota" } }));
    expect(html).toContain('class="chip chip-error"');
    expect(html).toContain('title="browser pod limit reached"');
    expect(html).toContain(">Error<");
  });

  it("prefixes the label when asked", () => {
    const html = renderToStaticMarkup(createElement(BrowserStateChip, { browser: { state: "online" }, prefix: "Browser" }));
    expect(html).toContain(">Browser online<");
    expect(html).toContain("chip-done");
  });
});
