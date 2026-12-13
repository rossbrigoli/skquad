"use client";

import { useSyncExternalStore } from "react";

// S-403: the banner is a pre-sized WebP at display width (1x and 2x),
// served as a static file without the runtime image optimiser, and only
// the active theme's artwork is requested. The theme is read from the
// data-theme attribute the pre-paint script sets, so the first request is
// already the right one.
const BANNERS = {
  light: { src: "/about/skquad-light-340.webp", src2x: "/about/skquad-light-680.webp", width: 340, height: 255 },
  dark: { src: "/about/skquad-dark-340.webp", src2x: "/about/skquad-dark-680.webp", width: 340, height: 113 },
} as const;

type BannerTheme = keyof typeof BANNERS;

function subscribeTheme(onChange: () => void): () => void {
  const observer = new MutationObserver(onChange);
  observer.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
  return () => observer.disconnect();
}

function readTheme(): BannerTheme {
  return document.documentElement.getAttribute("data-theme") === "dark" ? "dark" : "light";
}

export function AboutBanner() {
  const theme = useSyncExternalStore<BannerTheme | null>(subscribeTheme, readTheme, () => null);
  if (!theme) return <div className="about-banner" />;
  const b = BANNERS[theme];
  return (
    <div className="about-banner">
      {/* eslint-disable-next-line @next/next/no-img-element -- pre-sized static WebP; the runtime optimiser is what made this slow */}
      <img
        key={theme}
        src={b.src}
        srcSet={`${b.src} 1x, ${b.src2x} 2x`}
        alt="Skquad"
        className="about-banner-img"
        width={b.width}
        height={b.height}
        decoding="async"
        fetchPriority="high"
      />
    </div>
  );
}
