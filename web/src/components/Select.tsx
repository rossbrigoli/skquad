"use client";

// S-436: one themed dropdown for the whole app. The native <select> opens
// the browser's own list, which ignores the theme (a dark OS list on the
// light theme). This control looks and behaves like the Dashboard date
// range picker (S-416): a button that shows the choice and opens a small
// list below it.
//
// Behaviour follows the ARIA "select-only combobox" pattern: focus stays on
// the button (role="combobox"); aria-activedescendant names the highlighted
// option. Keys: ArrowDown/ArrowUp/Home/End move, Enter/Space pick, Escape
// closes, Tab picks nothing and moves on, typing jumps to a matching option.
//
// The list is portalled out of the field's <label> (so its text does not
// join the control's accessible name, and a click on it does not "click"
// the labelled button) into the nearest <dialog>, or the page body. Inside
// a modal dialog it must stay in the dialog's DOM, or it would be inert.
// It is a popover="manual" element, so it renders in the top layer: never
// clipped by a scrolling card, and above a modal dialog. It is placed with
// position: fixed from the button's rectangle, and follows on scroll.

import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type CSSProperties,
  type KeyboardEvent,
  type MouseEvent,
} from "react";
import { createPortal } from "react-dom";
import { IconChevronDown } from "./icons";

export type SelectOption = {
  readonly value: string;
  readonly label: string;
  readonly disabled?: boolean;
  // Options with the same group are listed under that heading, in the
  // order the groups first appear (the old <optgroup>).
  readonly group?: string;
};

export type SelectProps = {
  readonly value: string;
  readonly onChange: (value: string) => void;
  readonly options: readonly SelectOption[];
  // Shown when value matches no option (the old disabled "Select…" option).
  readonly placeholder?: string;
  readonly id?: string;
  readonly disabled?: boolean;
  readonly className?: string;
  readonly style?: CSSProperties;
  readonly "aria-label"?: string;
  // "bare" drops the button chrome, for a select inside a styled wrapper
  // such as the audit page's filter chips.
  readonly variant?: "button" | "bare";
};

type Placement = { top?: number; bottom?: number; left: number; minWidth: number; maxHeight: number };

const GAP = 4;
const EDGE = 8;
const MAX_LIST_HEIGHT = 320;
const TYPEAHEAD_RESET_MS = 600;

// Without the Popover API (old browsers, jsdom) the list stays a plain
// fixed-position element: a [popover] that cannot be shown stays hidden.
// The list only renders after a click, so this never runs on the server.
function supportsPopover(): boolean {
  return typeof HTMLElement !== "undefined" && typeof HTMLElement.prototype.showPopover === "function";
}

function firstEnabled(options: readonly SelectOption[], from: number, step: 1 | -1): number {
  for (let i = from; i >= 0 && i < options.length; i += step) {
    if (!options[i].disabled) return i;
  }
  return -1;
}

// Grouped options are shown group by group; the list order must match the
// shown order so arrow keys walk the list as the user sees it.
function displayOrder(options: readonly SelectOption[]): SelectOption[] {
  if (!options.some((o) => o.group)) return [...options];
  const groups = new Map<string, SelectOption[]>();
  const ungrouped: SelectOption[] = [];
  for (const o of options) {
    if (!o.group) {
      ungrouped.push(o);
      continue;
    }
    const list = groups.get(o.group);
    if (list) list.push(o);
    else groups.set(o.group, [o]);
  }
  return [...ungrouped, ...[...groups.values()].flat()];
}

// fieldLabelOf names the list after the field: the <label> text without
// the button's own text (the shown choice).
function fieldLabelOf(trigger: HTMLButtonElement | null): string {
  const label = trigger?.labels?.[0];
  if (!label) return "";
  const own = trigger.textContent ?? "";
  return (label.textContent ?? "").replace(own, "").trim();
}

function placeBelowOrAbove(trigger: DOMRect): Placement {
  const below = window.innerHeight - trigger.bottom - GAP - EDGE;
  const above = trigger.top - GAP - EDGE;
  const left = Math.max(EDGE, trigger.left);
  if (below >= Math.min(MAX_LIST_HEIGHT, 200) || below >= above) {
    return { top: trigger.bottom + GAP, left, minWidth: trigger.width, maxHeight: Math.min(MAX_LIST_HEIGHT, below) };
  }
  return {
    bottom: window.innerHeight - trigger.top + GAP,
    left,
    minWidth: trigger.width,
    maxHeight: Math.min(MAX_LIST_HEIGHT, above),
  };
}

export function Select({
  value,
  onChange,
  options: given,
  placeholder = "Select…",
  id,
  disabled = false,
  className,
  style,
  "aria-label": ariaLabel,
  variant = "button",
}: SelectProps) {
  const options = displayOrder(given);
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(-1);
  const [placement, setPlacement] = useState<Placement | null>(null);
  const [host, setHost] = useState<HTMLElement | null>(null);
  const [listName, setListName] = useState("");
  const rootRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const popoverRef = useRef<HTMLDivElement>(null);
  const typeahead = useRef({ text: "", at: 0 });
  const baseId = useId();
  const listId = `${baseId}-list`;
  const optionId = (i: number) => `${baseId}-opt-${i}`;

  const selectedIndex = options.findIndex((o) => o.value === value);
  const selected = selectedIndex >= 0 ? options[selectedIndex] : undefined;

  const openList = useCallback(
    (highlight?: number) => {
      if (disabled) return;
      setActive(highlight ?? (selectedIndex >= 0 ? selectedIndex : firstEnabled(options, 0, 1)));
      const trigger = triggerRef.current;
      setHost(trigger?.closest("dialog") ?? document.body);
      setListName(ariaLabel ?? fieldLabelOf(trigger));
      setOpen(true);
    },
    // options is rebuilt each render; its length and the selection are what matter here.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [disabled, selectedIndex, options.length, ariaLabel],
  );

  const close = useCallback(() => {
    setOpen(false);
    setPlacement(null);
  }, []);

  const pick = (index: number) => {
    const option = options[index];
    if (!option || option.disabled) return;
    close();
    triggerRef.current?.focus();
    if (option.value !== value) onChange(option.value);
  };

  // Place the list next to the button, keep it there while anything
  // scrolls or the window resizes, and lift it into the top layer.
  useLayoutEffect(() => {
    if (!open) return undefined;
    const place = () => {
      const trigger = triggerRef.current;
      if (trigger) setPlacement(placeBelowOrAbove(trigger.getBoundingClientRect()));
    };
    place();
    const popover = popoverRef.current;
    if (popover && supportsPopover() && !popover.matches(":popover-open")) {
      popover.showPopover();
    }
    window.addEventListener("scroll", place, true);
    window.addEventListener("resize", place);
    return () => {
      window.removeEventListener("scroll", place, true);
      window.removeEventListener("resize", place);
    };
  }, [open, host]);

  // Keep a wide list on screen: shift it left if it runs past the edge.
  useLayoutEffect(() => {
    const popover = popoverRef.current;
    if (!open || !popover || !placement) return;
    const overflow = placement.left + popover.offsetWidth - (window.innerWidth - EDGE);
    if (overflow > 0) popover.style.left = `${Math.max(EDGE, placement.left - overflow)}px`;
  }, [open, placement]);

  // Close on a press outside the control, as the date range picker does.
  useEffect(() => {
    if (!open) return undefined;
    const onPointer = (e: globalThis.MouseEvent) => {
      const target = e.target as Node;
      if (!rootRef.current?.contains(target) && !popoverRef.current?.contains(target)) close();
    };
    document.addEventListener("mousedown", onPointer);
    return () => document.removeEventListener("mousedown", onPointer);
  }, [open, close]);

  // Bring the highlighted option into view while moving with the keys.
  useEffect(() => {
    if (!open || active < 0) return;
    const el = document.getElementById(optionId(active));
    el?.scrollIntoView?.({ block: "nearest" });
    // optionId only depends on baseId, which never changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, active]);

  const move = (from: number, step: 1 | -1) => {
    const next = firstEnabled(options, from, step);
    if (next >= 0) setActive(next);
  };

  const typeTo = (key: string) => {
    const now = Date.now();
    const state = typeahead.current;
    state.text = now - state.at > TYPEAHEAD_RESET_MS ? key : state.text + key;
    state.at = now;
    const needle = state.text.toLowerCase();
    const start = open && active >= 0 ? active : selectedIndex;
    // A repeated single letter cycles through the options with that letter.
    const from = needle.length === 1 ? start + 1 : Math.max(start, 0);
    const order = [...options.keys()].map((_, i) => (from + i) % options.length);
    const hit = order.find((i) => !options[i].disabled && options[i].label.toLowerCase().startsWith(needle));
    if (hit === undefined) return;
    if (open) setActive(hit);
    else if (options[hit].value !== value) onChange(options[hit].value);
  };

  const onKeyDown = (e: KeyboardEvent<HTMLButtonElement>) => {
    if (disabled) return;
    const { key } = e;
    if (!open) {
      if (key === "ArrowDown" || key === "ArrowUp" || key === "Enter" || key === " ") {
        e.preventDefault();
        openList();
      } else if (key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
        typeTo(key);
      }
      return;
    }
    switch (key) {
      case "ArrowDown":
        e.preventDefault();
        move(active + 1, 1);
        return;
      case "ArrowUp":
        e.preventDefault();
        move(active - 1, -1);
        return;
      case "Home":
      case "PageUp":
        e.preventDefault();
        move(0, 1);
        return;
      case "End":
      case "PageDown":
        e.preventDefault();
        move(options.length - 1, -1);
        return;
      case "Enter":
      case " ":
        e.preventDefault();
        pick(active);
        return;
      case "Escape":
        // Stop here so an enclosing modal dialog stays open.
        e.preventDefault();
        e.stopPropagation();
        close();
        return;
      case "Tab":
        close();
        return;
      default:
        if (key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
          e.preventDefault();
          typeTo(key);
        }
    }
  };

  // A press in the list must not move focus off the combobox button.
  const keepFocus = (e: MouseEvent) => e.preventDefault();

  // Consecutive options of one group become one role="group" section.
  const sections: { group?: string; items: number[] }[] = [];
  options.forEach((o, i) => {
    const last = sections.at(-1);
    if (last && last.group === o.group) last.items.push(i);
    else sections.push({ group: o.group, items: [i] });
  });

  const popoverStyle: CSSProperties | undefined = placement
    ? {
        top: placement.top,
        bottom: placement.bottom,
        left: placement.left,
        minWidth: placement.minWidth,
        maxHeight: placement.maxHeight,
      }
    : undefined;

  const rootClass = ["select", variant === "bare" ? "select-bare" : "", className ?? ""].filter(Boolean).join(" ");

  // Sonar's "use the native element" rules (S6819 and friends) do not fit
  // here: the native <select> is what this replaces, because its list
  // cannot be themed. The roles follow the APG select-only combobox, and
  // all keys are handled on the combobox button (aria-activedescendant).
  const renderOption = (i: number) => {
    const o = options[i];
    const classes = ["select-option"];
    if (i === selectedIndex) classes.push("selected");
    if (i === active) classes.push("active");
    return (
      <div role="option" // NOSONAR: APG listbox option; keys are on the combobox
        key={`o-${o.value}-${i}`}
        id={optionId(i)}
        aria-selected={i === selectedIndex}
        aria-disabled={o.disabled || undefined}
        data-value={o.value}
        className={classes.join(" ")}
        onMouseEnter={() => !o.disabled && setActive(i)}
        onClick={() => pick(i)}
      >
        {o.label}
      </div>
    );
  };

  const list = (
    <div className="select-popover" // NOSONAR: mousedown only keeps focus on the combobox
      ref={popoverRef}
      popover={supportsPopover() ? "manual" : undefined}
      style={popoverStyle}
      onMouseDown={keepFocus}
    >
      <div role="listbox" // NOSONAR: APG listbox, the themed stand-in for <select>
        id={listId}
        aria-label={listName || undefined}
        className="select-list"
      >
        {sections.map((section, k) =>
          section.group ? (
            <div role="group" // NOSONAR: the themed stand-in for <optgroup>
              key={`g-${section.group}-${k}`}
              aria-labelledby={`${baseId}-g-${k}`}
              className="select-section"
            >
              <div id={`${baseId}-g-${k}`} className="select-group">
                {section.group}
              </div>
              {section.items.map(renderOption)}
            </div>
          ) : (
            section.items.map(renderOption)
          ),
        )}
      </div>
    </div>
  );

  return (
    <div className={rootClass} ref={rootRef} style={style}>
      <button role="combobox" // NOSONAR: APG select-only combobox, the themed stand-in for <select>
        ref={triggerRef}
        id={id}
        type="button"
        className={variant === "bare" ? "select-trigger" : "btn select-trigger"}
        aria-label={ariaLabel}
        aria-haspopup="listbox"
        aria-expanded={open}
        aria-controls={open ? listId : undefined}
        aria-activedescendant={open && active >= 0 ? optionId(active) : undefined}
        data-value={value}
        disabled={disabled}
        onClick={() => (open ? close() : openList())}
        onKeyDown={onKeyDown}
      >
        <span className={selected ? "select-value" : "select-value select-placeholder"}>
          {selected ? selected.label : placeholder}
        </span>
        <span className="select-chevron" aria-hidden="true">
          <IconChevronDown />
        </span>
      </button>
      {open && host ? createPortal(list, host) : null}
    </div>
  );
}
