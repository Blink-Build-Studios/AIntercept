import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AttributionProvider, CredentialType } from "../../lib/attribution";
import { BY_REASON, TYPE_OPTIONS } from "../AttributionHeadline/specimens";
import { UnresolvedFilters } from "./UnresolvedFilters";

const noop = () => undefined;

describe("UnresolvedFilters (handoff §11V.7)", () => {
  it("has no sort control, and says the list's fixed order", () => {
    const c = render(<UnresolvedFilters byReason={BY_REASON} active={null} q="" onReason={noop} onQuery={noop} />).container;
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(c.textContent).toContain("most model calls first");
  });

  it("the Type menu: a listbox of provider · type with counts, picked by the keyboard; focus returns to its button", () => {
    const picked: [AttributionProvider, CredentialType][] = [];
    render(<UnresolvedFilters byReason={BY_REASON} active={null} q="" types={TYPE_OPTIONS} onReason={noop} onQuery={noop} onScope={(p, t) => picked.push([p, t])} onClearScope={noop} />);
    const button = screen.getByRole("button", { name: "Type: all ▾" });
    expect(button.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(button);
    expect(button.getAttribute("aria-expanded")).toBe("true");
    const list = screen.getByRole("listbox", { name: "Credential type" });
    const options = screen.getAllByRole("option");
    expect(options).toHaveLength(TYPE_OPTIONS.length + 1);
    expect(options[0]?.textContent).toBe("All types");
    expect(options.map((o) => o.textContent)).toContain("Anthropic · Other or unknown3");
    fireEvent.keyDown(list, { key: "ArrowDown" });
    fireEvent.keyDown(list, { key: "ArrowDown" });
    fireEvent.keyDown(list, { key: "ArrowDown" });
    fireEvent.keyDown(list, { key: "Enter" });
    expect(picked).toEqual([["anthropic", "api_key"]]);
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(document.activeElement).toBe(button);
  });

  it("Esc closes the menu without a pick", () => {
    const picked: unknown[] = [];
    render(<UnresolvedFilters byReason={BY_REASON} active={null} q="" types={TYPE_OPTIONS} onReason={noop} onQuery={noop} onScope={(...a) => picked.push(a)} />);
    fireEvent.click(screen.getByRole("button", { name: "Type: all ▾" }));
    fireEvent.keyDown(screen.getByRole("listbox"), { key: "Escape" });
    expect(screen.queryByRole("listbox")).toBeNull();
    expect(picked).toEqual([]);
  });

  it("a provider and type set: the menu names it, and its chip removes it", () => {
    let cleared = 0;
    render(<UnresolvedFilters byReason={BY_REASON} active={null} q="" provider="anthropic" type="api_key" types={TYPE_OPTIONS} onReason={noop} onQuery={noop} onClearScope={() => cleared++} />);
    expect(screen.getByRole("button", { name: "Type: Anthropic · API key ▾" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Remove filter: Anthropic · API key" }));
    expect(cleared).toBe(1);
  });

  it("lists only the reasons with credentials, and the active one (AttributionFiltered: `All 1 · No lookup 1`)", () => {
    const one = { refused: 0, no_lookup: 1, unexpected: 0, unreachable: 0, invalid: 0, pending: 0 };
    const { rerender } = render(<UnresolvedFilters byReason={one} active={null} q="" onReason={noop} onQuery={noop} />);
    const names = () => screen.getAllByRole("button", { pressed: false }).concat(screen.getAllByRole("button", { pressed: true })).map((b) => b.textContent);
    expect(names().sort()).toEqual(["All 1", "No lookup 1"]);
    rerender(<UnresolvedFilters byReason={one} active="refused" q="" onReason={noop} onQuery={noop} />);
    expect(names().sort()).toEqual(["All 1", "No lookup 1", "Refused 0"]);
  });
});
