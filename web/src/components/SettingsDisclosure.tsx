"use client";

import { useEffect, useId, useState, type ReactNode } from "react";
import { initialExpanded, persistExpanded } from "../lib/collapsible";

function sessionStore() {
  if (typeof window === "undefined" || !window.sessionStorage) return null;
  return window.sessionStorage;
}

function hashTargets(id: string): boolean {
  return typeof window !== "undefined" && window.location.hash === `#${id}`;
}

// S-416 (UI v3 design): one row of a settings card that opens in place.
// The closed row shows the block's title and a one-line summary of what is
// inside. The open state persists for the browser session (as Collapsible
// does), and a link to #id (the settings index, another row) opens it.
export function SettingsDisclosure({
  id,
  title,
  summary,
  children,
}: {
  readonly id: string;
  readonly title: string;
  readonly summary?: ReactNode;
  readonly children: ReactNode;
}) {
  const bodyId = `${id}-body-${useId()}`;
  const [open, setOpen] = useState<boolean>(() => hashTargets(id) || initialExpanded(id, sessionStore(), false));

  useEffect(() => {
    // Set state only from the event, never in the effect body.
    const onHash = () => {
      if (!hashTargets(id)) return;
      setOpen(true);
      persistExpanded(sessionStore(), id, true);
    };
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, [id]);

  function toggle() {
    const next = !open;
    setOpen(next);
    persistExpanded(sessionStore(), id, next);
  }

  return (
    <div id={id} className={open ? "settings-disclosure is-open" : "settings-disclosure"}>
      <button
        type="button"
        className="settings-disclosure-toggle"
        aria-expanded={open}
        aria-controls={bodyId}
        onClick={toggle}
      >
        <svg
          className="settings-disclosure-chevron"
          width="14"
          height="14"
          viewBox="0 0 24 24"
          fill="none"
          stroke="currentColor"
          strokeWidth="2"
          aria-hidden="true"
        >
          <path d="m9 18 6-6-6-6" />
        </svg>
        <span className="settings-disclosure-title">{title}</span>
        {summary ? <span className="settings-disclosure-summary">{summary}</span> : null}
      </button>
      {open ? (
        <div id={bodyId} className="settings-disclosure-body">
          {children}
        </div>
      ) : null}
    </div>
  );
}
