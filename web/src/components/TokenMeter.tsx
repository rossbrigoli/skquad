"use client";

import { useEffect, useId, useRef, useState } from "react";
import { meterLevel, meterPercent } from "../lib/prompt";
import { Loading } from "./Loading";
import { IconAbout } from "./icons";

const formatTokens = (value: number) => value.toLocaleString("en-US");
const tokenCount = (value: number) => `${formatTokens(value)} ${value === 1 ? "token" : "tokens"}`;

function TokenHelp({ softWarn, hardCap }: { readonly softWarn: number; readonly hardCap: number }) {
  const id = useId();
  const root = useRef<HTMLSpanElement>(null);
  const [mode, setMode] = useState<"closed" | "preview" | "pinned">("closed");
  const [below, setBelow] = useState(false);
  const open = mode !== "closed";

  function show(next: "preview" | "pinned") {
    if (mode === "pinned") return;
    // The agent form scrolls inside a dialog with a fixed header and footer.
    // Prefer the space above the icon unless it's near the top of the panel.
    const button = root.current;
    if (button) {
      const top = button.closest(".modal-body")?.getBoundingClientRect().top ?? 0;
      setBelow(button.getBoundingClientRect().top - Math.max(0, top) < 160);
    }
    setMode(next);
  }

  useEffect(() => {
    if (!open) return;
    function dismissOutside(event: PointerEvent) {
      if (!root.current?.contains(event.target as Node)) setMode("closed");
    }
    function dismissOnEscape(event: KeyboardEvent) {
      if (event.key !== "Escape") return;
      // Dismiss the help first, leaving the enclosing New agent dialog open.
      event.preventDefault();
      setMode("closed");
    }
    document.addEventListener("pointerdown", dismissOutside);
    document.addEventListener("keydown", dismissOnEscape);
    return () => {
      document.removeEventListener("pointerdown", dismissOutside);
      document.removeEventListener("keydown", dismissOnEscape);
    };
  }, [open]);

  return (
    <span
      ref={root}
      className="token-meter-info"
      onPointerEnter={(event) => { if (event.pointerType === "mouse") show("preview"); }}
      onPointerLeave={() => { if (mode === "preview") setMode("closed"); }}
    >
      <button
        type="button"
        className="icon-btn token-meter-info-button"
        aria-label="About token usage"
        aria-expanded={open}
        aria-describedby={open ? id : undefined}
        onFocus={(event) => { if (event.currentTarget.matches(":focus-visible")) show("preview"); }}
        onBlur={() => setMode("closed")}
        onClick={() => mode === "pinned" ? setMode("closed") : show("pinned")}
      >
        <IconAbout size={16} />
      </button>
      {open && (
        <span id={id} role="tooltip" className={`token-meter-help${below ? " is-below" : ""}`}>
          <span>Tokens are pieces of text the AI reads. The count updates as you edit.</span>
          {softWarn > 0 && softWarn < hardCap && (
            <span className="token-meter-limit">Warning above <strong>{tokenCount(softWarn)}</strong></span>
          )}
          <span className="token-meter-limit">Maximum <strong>{tokenCount(hardCap)}</strong></span>
        </span>
      )}
    </span>
  );
}

// TokenMeter: horizontal bar for one prompt tier. Caps come from the API
// (soft_warn / hard_cap) — never hardcoded in the UI. Level semantics
// match the control-plane: over only when the cap is exceeded.
export function TokenMeter({
  tokens,
  softWarn,
  hardCap,
  levelOverride,
}: {
  readonly tokens: number;
  readonly softWarn: number;
  readonly hardCap: number;
  /** e.g. "checking" while a debounced validate is in flight. */
  readonly levelOverride?: "checking" | null;
}) {
  const level = meterLevel(tokens, softWarn, hardCap);
  const pct = meterPercent(tokens, hardCap);
  const checking = levelOverride === "checking";
  const used = formatTokens(tokens);
  const limit = formatTokens(hardCap);
  return (
    <div className={`token-meter meter-${level}${checking ? " meter-checking" : ""}`}>
      <div className="token-meter-head">
        <span className="token-meter-title">
          Token usage
          <TokenHelp softWarn={softWarn} hardCap={hardCap} />
        </span>
        <span className="token-meter-label mono" aria-hidden="true">{checking ? <Loading>Checking…</Loading> : `${used} / ${limit}`}</span>
      </div>
      <meter
        className="sr-only"
        min={0}
        max={Math.max(hardCap, 1)}
        value={Math.min(tokens, hardCap)}
        aria-label="Token usage"
        aria-valuetext={`${used} of ${limit} tokens`}
        aria-busy={checking}
      >
        {`${pct}%`}
      </meter>
      <div className="token-meter-track" aria-hidden="true">
        {tokens > 0 && hardCap > 0 && <div className="token-meter-fill" style={{ width: `${pct}%` }} />}
      </div>
      {!checking && level === "warn" && (
        <span className="token-meter-flag">
          {tokens === hardCap ? "Limit reached" : `Near the limit · ${tokenCount(hardCap - tokens)} left`}
        </span>
      )}
      {!checking && level === "over" && (
        <span className="token-meter-flag">Over the limit by {tokenCount(tokens - hardCap)}</span>
      )}
    </div>
  );
}
