"use client";

import { useEffect, useState, type ReactNode } from "react";
import { pickActiveSection } from "../lib/settingsNav";
import { orText, plural } from "../lib/format";
import { Loading } from "./Loading";

// S-416 (UI v3 design): the pieces every settings page shares, drawn as on
// the AgentSettings board: an index of sections that follows the scroll,
// titled sections of cards, inputs with their unit inside the box, and one
// save bar pinned to the bottom of the view.

export type SettingsNavSection = { readonly id: string; readonly label: string; readonly danger?: boolean };

// S-416: a text input with its unit drawn inside the box ("900 | sec").
export function UnitInput({
  id,
  label,
  unit,
  value,
  onChange,
  placeholder,
  disabled,
  invalid,
}: {
  readonly id?: string;
  readonly label?: string;
  readonly unit: string | null;
  readonly value: string;
  readonly onChange: (value: string) => void;
  readonly placeholder?: string;
  readonly disabled?: boolean;
  readonly invalid?: boolean;
}) {
  return (
    <div className={disabled ? "unit-input is-disabled" : "unit-input"}>
      <input
        id={id}
        aria-label={label}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        inputMode="decimal"
        className="mono"
        placeholder={placeholder}
        disabled={disabled}
        aria-invalid={invalid || undefined}
      />
      {unit ? (
        <span className="unit-input-unit" aria-hidden="true">
          {unit}
        </span>
      ) : null}
    </div>
  );
}

export function SettingsSaveBar({
  changes,
  savedNote,
  blockers,
  error,
  busy,
  saveDisabled,
  onDiscard,
  onSave,
  saveLabel = "Save changes",
}: {
  readonly changes: number;
  readonly savedNote: string;
  readonly blockers: string[];
  readonly error: string;
  readonly busy: boolean;
  readonly saveDisabled: boolean;
  readonly onDiscard: () => void;
  readonly onSave: () => void;
  /** What the button saves, where the page holds more than one form. */
  readonly saveLabel?: string;
}) {
  const dirty = changes > 0;
  return (
    <div className={dirty ? "settings-save-bar is-dirty" : "settings-save-bar"}>
      <span className="settings-save-dot" aria-hidden="true" />
      <output className="config-save-state">
        {dirty ? `${plural(changes, "unsaved change")}` : orText(savedNote, "All changes saved")}
      </output>
      {blockers.map((msg) => (
        <span key={msg} className="settings-save-blocker">
          {msg}
        </span>
      ))}
      {error ? (
        <span className="settings-save-error" role="alert">
          {error}
        </span>
      ) : null}
      <button type="button" className="btn btn-ghost" disabled={!dirty || busy} onClick={onDiscard}>
        Discard
      </button>
      <button type="button" className="btn btn-primary" disabled={saveDisabled} onClick={onSave}>
        {busy ? <Loading>Saving…</Loading> : saveLabel}
      </button>
    </div>
  );
}

// S-416: the settings index. Highlights the section in view as the page
// scrolls (any scroll container: the listener captures).
export function SettingsNav({ sections }: { readonly sections: readonly SettingsNavSection[] }) {
  const [active, setActive] = useState(sections[0]?.id ?? "");
  useEffect(() => {
    const onScroll = () => {
      const doc = document.documentElement;
      const atBottom = window.innerHeight + window.scrollY >= doc.scrollHeight - 4;
      const tops = sections.map((s) => ({
        id: s.id,
        top: document.getElementById(s.id)?.getBoundingClientRect().top ?? Number.POSITIVE_INFINITY,
      }));
      setActive(pickActiveSection(tops, atBottom));
    };
    window.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => window.removeEventListener("scroll", onScroll, { capture: true });
  }, [sections]);
  return (
    <nav className="settings-nav" aria-label="Settings sections">
      {sections.map((sec) => {
        const classes = [sec.danger ? "is-danger" : "", sec.id === active ? "is-active" : ""]
          .filter(Boolean)
          .join(" ");
        return (
          <a
            key={sec.id}
            href={`#${sec.id}`}
            className={classes || undefined}
            aria-current={sec.id === active ? "location" : undefined}
            onClick={() => setActive(sec.id)}
          >
            {sec.label}
          </a>
        );
      })}
    </nav>
  );
}

export function SettingsSection({
  id,
  title,
  hint,
  danger,
  children,
}: {
  readonly id: string;
  readonly title: string;
  readonly hint?: string;
  readonly danger?: boolean;
  readonly children: ReactNode;
}) {
  return (
    <section id={id} className="settings-section" aria-labelledby={`${id}-title`}>
      <header className="settings-section-head">
        <div>
          <h2 id={`${id}-title`} className={danger ? "is-danger" : undefined}>
            {title}
          </h2>
          {hint ? <p>{hint}</p> : null}
        </div>
      </header>
      {children}
    </section>
  );
}
