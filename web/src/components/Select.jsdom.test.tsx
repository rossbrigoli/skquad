import { describe, expect, it, vi } from "vitest";
import { useState } from "react";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Select, type SelectOption } from "./Select";

// S-436: the themed dropdown that replaced every native <select>.

const FRUIT: SelectOption[] = [
  { value: "", label: "All fruit" },
  { value: "apple", label: "Apple" },
  { value: "banana", label: "Banana" },
  { value: "blueberry", label: "Blueberry" },
  { value: "cherry", label: "Cherry" },
];

function Harness({
  initial = "",
  options = FRUIT,
  onChange,
  disabled,
  placeholder,
}: {
  readonly initial?: string;
  readonly options?: SelectOption[];
  readonly onChange?: (v: string) => void;
  readonly disabled?: boolean;
  readonly placeholder?: string;
}) {
  const [value, setValue] = useState(initial);
  return (
    <label className="field">
      <span>Fruit</span>
      <Select
        value={value}
        options={options}
        disabled={disabled}
        placeholder={placeholder}
        onChange={(v) => {
          setValue(v);
          onChange?.(v);
        }}
      />
    </label>
  );
}

const trigger = () => screen.getByRole("combobox", { name: "Fruit" });
const list = () => screen.getByRole("listbox");

describe("Select (S-436)", () => {
  it("is a labelled combobox that shows the chosen label", () => {
    render(<Harness initial="banana" />);
    expect(trigger()).toHaveTextContent("Banana");
    expect(trigger()).toHaveAttribute("aria-expanded", "false");
    expect(trigger()).toHaveAttribute("data-value", "banana");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  });

  it("opens on click, marks the selection and picks with the mouse", async () => {
    const onChange = vi.fn();
    render(<Harness initial="apple" onChange={onChange} />);
    await userEvent.click(trigger());
    expect(trigger()).toHaveAttribute("aria-expanded", "true");
    expect(within(list()).getByRole("option", { name: "Apple" })).toHaveAttribute("aria-selected", "true");
    await userEvent.click(within(list()).getByRole("option", { name: "Cherry" }));
    expect(onChange).toHaveBeenCalledWith("cherry");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(trigger()).toHaveTextContent("Cherry");
    expect(trigger()).toHaveFocus();
  });

  it("picking inside a <label> does not reopen the list", async () => {
    render(<Harness />);
    await userEvent.click(trigger());
    await userEvent.click(within(list()).getByRole("option", { name: "Banana" }));
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  });

  it("re-picking the current option does not fire onChange", async () => {
    const onChange = vi.fn();
    render(<Harness initial="apple" onChange={onChange} />);
    await userEvent.click(trigger());
    await userEvent.click(within(list()).getByRole("option", { name: "Apple" }));
    expect(onChange).not.toHaveBeenCalled();
  });

  it("works from the keyboard: arrows, Home/End, Enter, Escape", async () => {
    const onChange = vi.fn();
    render(<Harness initial="apple" onChange={onChange} />);
    trigger().focus();
    await userEvent.keyboard("{ArrowDown}");
    expect(trigger()).toHaveAttribute("aria-expanded", "true");
    const activeLabel = () => document.getElementById(trigger().getAttribute("aria-activedescendant") ?? "")?.textContent;
    expect(activeLabel()).toBe("Apple");
    await userEvent.keyboard("{ArrowDown}");
    expect(activeLabel()).toBe("Banana");
    await userEvent.keyboard("{End}");
    expect(activeLabel()).toBe("Cherry");
    await userEvent.keyboard("{Home}");
    expect(activeLabel()).toBe("All fruit");
    await userEvent.keyboard("{ArrowUp}");
    expect(activeLabel()).toBe("All fruit");
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(onChange).not.toHaveBeenCalled();
    await userEvent.keyboard("{Enter}{ArrowDown}{ArrowDown}{Enter}");
    expect(onChange).toHaveBeenCalledWith("blueberry");
  });

  it("typing jumps to a matching option; a repeated letter cycles", async () => {
    const onChange = vi.fn();
    render(<Harness initial="apple" onChange={onChange} />);
    trigger().focus();
    await userEvent.keyboard(" ");
    await userEvent.keyboard("b");
    const activeLabel = () => document.getElementById(trigger().getAttribute("aria-activedescendant") ?? "")?.textContent;
    expect(activeLabel()).toBe("Banana");
    await new Promise((r) => setTimeout(r, 700));
    await userEvent.keyboard("b");
    expect(activeLabel()).toBe("Blueberry");
    await userEvent.keyboard("{Enter}");
    expect(onChange).toHaveBeenCalledWith("blueberry");
  });

  it("Escape in the list does not reach an enclosing handler", async () => {
    const outer = vi.fn();
    render(
      // eslint-disable-next-line jsx-a11y/no-static-element-interactions -- test listener only
      <div onKeyDown={(e) => e.key === "Escape" && outer()}>
        <Harness />
      </div>,
    );
    await userEvent.click(trigger());
    await userEvent.keyboard("{Escape}");
    expect(outer).not.toHaveBeenCalled();
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  });

  it("closes on a press outside", async () => {
    render(
      <>
        <Harness />
        <button type="button">elsewhere</button>
      </>,
    );
    await userEvent.click(trigger());
    await userEvent.click(screen.getByRole("button", { name: "elsewhere" }));
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  });

  it("shows the placeholder when nothing matches and skips disabled options", async () => {
    const onChange = vi.fn();
    render(
      <Harness
        placeholder="Select provider…"
        onChange={onChange}
        options={[
          { value: "a", label: "Alpha", disabled: true },
          { value: "b", label: "Beta" },
        ]}
      />,
    );
    expect(trigger()).toHaveTextContent("Select provider…");
    trigger().focus();
    await userEvent.keyboard("{ArrowDown}");
    const activeLabel = () => document.getElementById(trigger().getAttribute("aria-activedescendant") ?? "")?.textContent;
    expect(activeLabel()).toBe("Beta");
    await userEvent.click(within(list()).getByRole("option", { name: "Alpha" }));
    expect(onChange).not.toHaveBeenCalled();
  });

  it("lists grouped options under their headings", async () => {
    render(
      <Harness
        options={[
          { value: "", label: "— choose —" },
          { value: "t1", label: "Tool One", group: "Tools" },
          { value: "g1", label: "Repo One", group: "Git" },
          { value: "t2", label: "Tool Two", group: "Tools" },
        ]}
      />,
    );
    await userEvent.click(trigger());
    const labels = (el: HTMLElement) => within(el).getAllByRole("option").map((o) => o.textContent);
    expect(labels(within(list()).getByRole("group", { name: "Tools" }))).toEqual(["Tool One", "Tool Two"]);
    expect(labels(within(list()).getByRole("group", { name: "Git" }))).toEqual(["Repo One"]);
    expect(within(list()).getAllByRole("option").map((o) => o.textContent)).toEqual(["— choose —", "Tool One", "Tool Two", "Repo One"]);
  });

  it("does nothing while disabled", async () => {
    const onChange = vi.fn();
    render(<Harness disabled onChange={onChange} />);
    expect(trigger()).toBeDisabled();
    await userEvent.click(trigger());
    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
  });
});
