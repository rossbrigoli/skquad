// S-436: test helpers for the themed dropdown (components/Select.tsx),
// which replaced the native <select>. userEvent.selectOptions only drives
// a native select, so tests open the list and click the option instead.

import { act, fireEvent, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

function listOf(trigger: HTMLElement): HTMLElement {
  const id = trigger.getAttribute("aria-controls");
  const list = id ? document.getElementById(id) : null;
  if (!list) throw new Error("the dropdown list is not open");
  return list;
}

function findOption(trigger: HTMLElement, choice: string): HTMLElement {
  const options = within(listOf(trigger)).getAllByRole("option");
  const hit =
    options.find((o) => o.dataset.value === choice) ?? options.find((o) => o.textContent?.trim() === choice);
  if (!hit) {
    const shown = options.map((o) => `${o.dataset.value ?? ""}=${o.textContent ?? ""}`).join(", ");
    throw new Error(`no option "${choice}" in the dropdown (${shown})`);
  }
  return hit;
}

// chooseOption opens the dropdown and clicks the option whose value or
// label is choice, the way userEvent.selectOptions picked a native option.
export async function chooseOption(trigger: HTMLElement, choice: string): Promise<void> {
  if (trigger.getAttribute("aria-expanded") !== "true") await userEvent.click(trigger);
  await userEvent.click(findOption(trigger, choice));
}

// pickOption is chooseOption for synchronous fireEvent tests.
export function pickOption(trigger: HTMLElement, choice: string): void {
  if (trigger.getAttribute("aria-expanded") !== "true") {
    act(() => {
      fireEvent.click(trigger);
    });
  }
  const option = findOption(trigger, choice);
  act(() => {
    fireEvent.click(option);
  });
}

// optionLabels opens the dropdown and lists its option labels, then
// closes it again.
export async function optionLabels(trigger: HTMLElement): Promise<string[]> {
  if (trigger.getAttribute("aria-expanded") !== "true") await userEvent.click(trigger);
  const labels = within(listOf(trigger))
    .getAllByRole("option")
    .map((o) => o.textContent?.trim() ?? "");
  await userEvent.click(trigger);
  return labels;
}

// selectedValue is the value a dropdown shows (the old select.value).
export function selectedValue(trigger: HTMLElement): string {
  return trigger.dataset.value ?? "";
}
