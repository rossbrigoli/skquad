// S-426: the model landscape fills its card. The landscape arrives after
// mount (the empty state renders first), so the width observer has to
// attach when the chart appears, not on mount.
import { render } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Landscape } from "../lib/modelLandscape";
import { ModelLandscape } from "./ModelLandscape";

type Observed = { cb: ResizeObserverCallback; el: Element | null };
const observers: Observed[] = [];

beforeEach(() => {
  observers.length = 0;
  vi.stubGlobal(
    "ResizeObserver",
    class {
      private readonly entry: Observed;
      constructor(cb: ResizeObserverCallback) {
        this.entry = { cb, el: null };
        observers.push(this.entry);
      }
      observe(el: Element) {
        this.entry.el = el;
      }
      disconnect() {
        this.entry.el = null;
      }
      unobserve() {}
    },
  );
});

afterEach(() => {
  vi.unstubAllGlobals();
});

const empty: Landscape = {
  points: [],
  legend: [],
  unplotted: [],
  priceDomain: [0.01, 100],
  contextDomain: [100_000, 1_000_000],
  priceTicks: [0.01, 1, 100],
  contextTicks: [100_000, 1_000_000],
};

const loaded: Landscape = {
  ...empty,
  points: [
    {
      id: "m1",
      name: "Model One",
      providerId: "p1",
      providerName: "Prov",
      color: "#888",
      context: 200_000,
      input: 1,
      output: 2,
      agents: 1,
      usedBy: "a1",
      free: false,
    },
  ],
  legend: [{ id: "p1", name: "Prov", color: "#888", count: 1 }],
};

describe("ModelLandscape width (S-426)", () => {
  it("observes the frame once the chart renders after an empty first paint", () => {
    const { container, rerender } = render(<ModelLandscape landscape={empty} />);
    expect(container.querySelector(".landscape-frame")).toBeNull();
    rerender(<ModelLandscape landscape={loaded} />);
    const frame = container.querySelector(".landscape-frame");
    const live = observers.find((o) => o.el === frame);
    expect(live).toBeTruthy();
    live!.cb([{ contentRect: { width: 1100 } } as ResizeObserverEntry], {} as ResizeObserver);
    rerender(<ModelLandscape landscape={loaded} />);
    expect(container.querySelector("svg.landscape-svg")?.getAttribute("width")).toBe("1100");
  });
});
