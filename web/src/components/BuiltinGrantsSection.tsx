"use client";

import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Loading } from "./Loading";
import { ToggleSwitch } from "./ToggleSwitch";
import {
  PLATFORM_DISABLED_LABEL,
  SQUAD_OWNER_ONLY_NOTE,
  builtinGrantErrorText,
  builtinToolDescription,
  groupMemberNames,
  groupState,
  groupStateLabel,
  otherGrantedTools,
  type BuiltinGrantChange,
  type BuiltinGrantGroup,
  type GroupStateKind,
} from "../lib/builtinGrants";
import type { BuiltinGrantsState } from "../lib/useBuiltinGrants";

// S-390 (ADR-0023): the agent's built-in tool grants, on the agent's
// Settings tab. One row per group (from GET /builtin-grants, so the
// control plane owns the grouping), with a derived state badge
// (Granted / Partial n/m / Not granted), Grant all / Revoke all, and,
// expanded, a switch per tool. Group buttons are set operations on the
// group's CURRENT members only: they never touch another group or the
// Other bucket. A granted tool in no group shows under Other, so it stays
// visible. It is read-only: the control plane keeps stored names it does
// not know (ADR-0023) and a PUT can only carry grouped names, so nothing
// here can revoke them.
//
// A platform-disabled tool stays grantable (the grant is the owner's
// decision, the flag the admin's) and is labelled so. browser is not
// here: it follows the Web Browser resource grant (Grant access → Tools).
//
// Hidden when the control plane has no /builtin-grants (older image,
// 404). Every control is disabled while a write is in flight, here or in
// Granted resources (`blocked`): a resource Revoke built from a read taken
// before a web_fetch grant commits would drop system-web and with it the
// web_fetch just granted (ADR-0023 D6).
//
// Keyboard and screen readers: controls are disabled with aria-disabled
// (they stay mounted and focusable, so the button just pressed keeps
// focus), each outcome is announced in a polite live region, and when a
// write removes the focused control (Other) focus moves to the heading.

const CHIP_CLASS: Record<GroupStateKind, string> = {
  granted: "chip chip-done",
  partial: "chip chip-in-review",
  none: "chip chip-idle",
};

// A button that, while off, stays focusable (aria-disabled) and ignores
// clicks.
function SoftButton({
  off,
  className,
  label,
  onClick,
  children,
}: Readonly<{ off: boolean; className: string; label: string; onClick: () => void; children: ReactNode }>) {
  return (
    <button
      type="button"
      className={className}
      aria-disabled={off ? true : undefined}
      aria-label={label}
      onClick={() => {
        if (!off) onClick();
      }}
    >
      {children}
    </button>
  );
}

type Change = (change: BuiltinGrantChange, outcome: string) => void;

function ToolRow({
  name,
  granted,
  enabled,
  busy,
  readOnly,
  onToggle,
}: Readonly<{
  name: string;
  granted: boolean;
  enabled: boolean;
  busy: boolean;
  readOnly: boolean;
  onToggle: (next: boolean) => void;
}>) {
  const description = builtinToolDescription(name);
  return (
    <div className="entity-row" data-testid={`builtin-grant-tool-${name}`}>
      <div className="entity-main">
        <span className="entity-title mono">{name}</span>
        {description ? <span className="entity-meta">{description}</span> : null}
        {!enabled ? <span className="entity-meta">{PLATFORM_DISABLED_LABEL}</span> : null}
      </div>
      <div className="entity-side">
        {readOnly ? (
          <span className={granted ? "chip chip-done" : "chip"}>{granted ? "Granted" : "Not granted"}</span>
        ) : (
          <ToggleSwitch checked={granted} disabled={busy} focusableWhenDisabled label={`${name} granted`} onToggle={onToggle} />
        )}
      </div>
    </div>
  );
}

// Grant all / Revoke all for a group. Both stay mounted (off when they
// would do nothing), so the one just pressed keeps focus once the state
// flips.
function GroupButtons({
  group,
  members,
  kind,
  busy,
  onChange,
}: Readonly<{ group: BuiltinGrantGroup; members: string[]; kind: GroupStateKind; busy: boolean; onChange: Change }>) {
  return (
    <>
      <SoftButton
        off={busy || kind === "granted"}
        className="btn btn-sm"
        label={`Grant all ${group.label}`}
        onClick={() => onChange({ add: members, remove: [] }, `${group.label}: all granted`)}
      >
        Grant all
      </SoftButton>
      <SoftButton
        off={busy || kind === "none"}
        className="btn btn-sm btn-danger"
        label={`Revoke all ${group.label}`}
        onClick={() => onChange({ add: [], remove: members }, `${group.label}: all revoked`)}
      >
        Revoke all
      </SoftButton>
    </>
  );
}

function disabledSummary(group: BuiltinGrantGroup): string {
  const off = group.tools.filter((t) => !t.enabled).length;
  if (off === 0) return "";
  if (off === group.tools.length) return PLATFORM_DISABLED_LABEL;
  return `${off} of ${group.tools.length} ${PLATFORM_DISABLED_LABEL.toLowerCase()}`;
}

function Chevron({ open }: Readonly<{ open: boolean }>) {
  return (
    <span className={`collapsible-chevron${open ? " collapsible-chevron-open" : ""}`} aria-hidden="true">
      <svg viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" strokeWidth="2">
        <path d="M4 6l4 4 4-4" />
      </svg>
    </span>
  );
}

// Same provider > model hierarchy markup as Settings → AI Models (S-128):
// a header row per group, its members indented below when expanded.
function GroupRows({
  group,
  granted,
  busy,
  readOnly,
  onChange,
}: Readonly<{
  group: BuiltinGrantGroup;
  granted: ReadonlySet<string>;
  busy: boolean;
  readOnly: boolean;
  onChange: Change;
}>) {
  const [open, setOpen] = useState(false);
  const listId = `builtin-grant-tools-${useId()}`;
  const state = groupState(group, [...granted]);
  const members = groupMemberNames(group);
  const disabled = disabledSummary(group);
  return (
    <div className="provider-group" data-testid={`builtin-grant-group-${group.key}`}>
      <div className="entity-row provider-header-row builtin-grant-header">
        <button
          type="button"
          className="icon-btn"
          aria-expanded={open}
          aria-controls={listId}
          aria-label={`${group.label} tools`}
          onClick={() => setOpen((o) => !o)}
        >
          <Chevron open={open} />
        </button>
        <div className="entity-main">
          <span className="entity-title">{group.label}</span>
          <span className="entity-meta mono">{members.join(", ")}</span>
          {disabled ? <span className="entity-meta">{disabled}</span> : null}
        </div>
        <div className="entity-side">
          <span className={CHIP_CLASS[state.kind]}>{groupStateLabel(state)}</span>
          {readOnly ? null : (
            <GroupButtons group={group} members={members} kind={state.kind} busy={busy} onChange={onChange} />
          )}
        </div>
      </div>
      {open ? (
        <div className="provider-models" id={listId}>
          {group.tools.map((t) => (
            <ToolRow
              key={t.name}
              name={t.name}
              granted={granted.has(t.name)}
              enabled={t.enabled}
              busy={busy}
              readOnly={readOnly}
              onToggle={(next) =>
                onChange(
                  next ? { add: [t.name], remove: [] } : { add: [], remove: [t.name] },
                  `${t.name} ${next ? "granted" : "revoked"}`,
                )
              }
            />
          ))}
        </div>
      ) : null}
    </div>
  );
}

// Granted tools in no group the API listed (e.g. after a control-plane
// rollback): always expanded, so they stay visible. Read-only. The PUT
// accepts only names a group lists (400 unknown_builtin_tool otherwise)
// and the control plane keeps stored names it does not know on every
// write, so these persist through any change here and no button could
// revoke them (PR #447 review).
function OtherRows({ names }: Readonly<{ names: string[] }>) {
  return (
    <div className="provider-group" data-testid="builtin-grant-group-other">
      <div className="entity-row provider-header-row builtin-grant-header">
        <div className="entity-main">
          <span className="entity-title">Other</span>
          <span className="entity-meta entity-meta-wrap">
            Granted, but not a tool this control plane knows. It keeps them as stored; changes here cannot revoke
            them.
          </span>
        </div>
        <div className="entity-side">
          <span className="chip chip-done">{`Granted ${names.length}`}</span>
        </div>
      </div>
      <div className="provider-models">
        {names.map((name) => {
          const description = builtinToolDescription(name);
          return (
            <div key={name} className="entity-row" data-testid={`builtin-grant-tool-${name}`}>
              <div className="entity-main">
                <span className="entity-title mono">{name}</span>
                {description ? <span className="entity-meta">{description}</span> : null}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

export function BuiltinGrantsSection({
  grants,
  blocked = false,
  readOnly = false,
}: Readonly<{
  grants: BuiltinGrantsState;
  // Another grant write (Granted resources) is in flight.
  blocked?: boolean;
  // A platform admin who does not own the squad: the grants, no changes.
  readOnly?: boolean;
}>) {
  const [writeError, setWriteError] = useState("");
  const [note, setNote] = useState("");
  const headingRef = useRef<HTMLHeadingElement>(null);
  // Set when a write succeeds; checked after the render that shows it.
  const focusCheck = useRef(false);
  useEffect(() => {
    if (!focusCheck.current) return;
    focusCheck.current = false;
    // The control that was used may be gone (the Other bucket): don't
    // leave keyboard focus on <body>.
    const active = document.activeElement;
    if (!active || active === document.body) headingRef.current?.focus();
  });
  const { view, error, errorStatus, reload, apply } = grants;
  const busy = grants.busy || blocked;

  // 404 = control plane without this endpoint (older image): hide.
  if (error && errorStatus === 404) return null;
  if (error) {
    return (
      <section style={{ marginTop: "var(--space-5)" }} data-testid="builtin-grants-section">
        <div className="section-head">
          <h2>Built-in tools</h2>
        </div>
        <div className="notice error" role="alert">
          Could not load this agent&apos;s built-in tool grants: {error}{" "}
          <button type="button" className="btn btn-sm" onClick={reload}>
            Retry
          </button>
        </div>
      </section>
    );
  }
  if (!view) return null;

  const granted = new Set(view.granted);
  const other = otherGrantedTools(view);
  function change(c: BuiltinGrantChange, outcome: string) {
    setWriteError("");
    setNote("");
    apply(c)
      .then(() => {
        focusCheck.current = true;
        setNote(outcome);
      })
      .catch((err: unknown) => setWriteError(builtinGrantErrorText(err)));
  }

  return (
    <section style={{ marginTop: "var(--space-5)" }} data-testid="builtin-grants-section" aria-busy={grants.busy}>
      <div className="section-head">
        <h2 ref={headingRef} tabIndex={-1}>
          Built-in tools
        </h2>
        <span className="entity-meta">{grants.busy ? <Loading>Saving…</Loading> : `${view.granted.length} granted`}</span>
      </div>
      {/* Always mounted, so screen readers pick up each outcome. */}
      <output className={note ? "notice" : undefined} aria-live="polite" data-testid="builtin-grants-note">
        {note}
      </output>
      <p className="field-hint">
        Which built-in tools this agent may use, by group. A granted tool also needs the platform to enable it
        (Settings → Tools); changes reach the agent at its next wake. The browser follows the Web Browser grant
        (+ Grant access → Tools).
      </p>
      {readOnly ? <p className="field-hint">{SQUAD_OWNER_ONLY_NOTE}</p> : null}
      {writeError ? (
        <div className="notice error" role="alert">
          {writeError}{" "}
          <button type="button" className="btn btn-sm" onClick={() => setWriteError("")}>
            Dismiss
          </button>
        </div>
      ) : null}
      <div className="entity-list">
        {view.groups.map((g) => (
          <GroupRows key={g.key} group={g} granted={granted} busy={busy} readOnly={readOnly} onChange={change} />
        ))}
        {other.length > 0 ? <OtherRows names={other} /> : null}
      </div>
    </section>
  );
}
