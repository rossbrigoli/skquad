// S-403: the About banner loads one pre-sized WebP for the active theme.
import { act, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { AboutBanner } from "./AboutBanner";

afterEach(() => document.documentElement.removeAttribute("data-theme"));

describe("AboutBanner", () => {
  it("requests only the active theme's artwork, 1x and 2x", () => {
    document.documentElement.setAttribute("data-theme", "dark");
    const { container } = render(<AboutBanner />);
    const img = screen.getByRole("img", { name: "Skquad" });
    expect(container.querySelectorAll("img")).toHaveLength(1);
    expect(img).toHaveAttribute("src", "/about/skquad-dark-340.webp");
    expect(img).toHaveAttribute("srcset", "/about/skquad-dark-340.webp 1x, /about/skquad-dark-680.webp 2x");
    expect(img).toHaveAttribute("width", "340");
    expect(img).toHaveAttribute("height", "113");
    expect(img.getAttribute("src")).not.toContain("_next/image");
  });

  it("follows a theme switch", async () => {
    document.documentElement.setAttribute("data-theme", "dark");
    render(<AboutBanner />);
    await act(async () => {
      document.documentElement.setAttribute("data-theme", "light");
      await Promise.resolve();
    });
    expect(screen.getByRole("img", { name: "Skquad" })).toHaveAttribute("src", "/about/skquad-light-340.webp");
  });

  it("treats a missing attribute as light", () => {
    render(<AboutBanner />);
    expect(screen.getByRole("img", { name: "Skquad" })).toHaveAttribute("height", "255");
  });
});
