"use client";

// S-241: shared enable/disable toggle switch. Used by the tool tiles
// (Settings > Tools grid) and the built-in tool config page so the
// enable/disable affordance is the same component everywhere. The look
// follows the S-195 dashboard switch language (pill track, sliding
// knob, --accent when on) as a single on/off control.

//
// focusableWhenDisabled (S-390): disable with aria-disabled instead of the
// native attribute, so a switch that is disabled while its own write runs
// keeps keyboard focus (a natively disabled focused button drops focus to
// <body>). Clicks are ignored while disabled either way.
export function ToggleSwitch({
  checked,
  onToggle,
  label,
  disabled = false,
  focusableWhenDisabled = false,
  className = "",
}: {
  readonly checked: boolean;
  readonly onToggle: (next: boolean) => void;
  readonly label: string;
  readonly disabled?: boolean;
  readonly focusableWhenDisabled?: boolean;
  readonly className?: string;
}) {
  const extraClass = className ? ` ${className}` : "";
  const soft = focusableWhenDisabled && disabled;
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      disabled={disabled && !focusableWhenDisabled}
      aria-disabled={soft ? true : undefined}
      className={`toggle-switch${checked ? " on" : ""}${extraClass}`}
      onClick={(e) => {
        // Tiles wrap this control next to (never inside) a <Link>; stop
        // the click from bubbling into navigation handlers anyway.
        e.preventDefault();
        e.stopPropagation();
        if (soft) return;
        onToggle(!checked);
      }}
    >
      <span className="toggle-switch-knob" aria-hidden="true" />
    </button>
  );
}
