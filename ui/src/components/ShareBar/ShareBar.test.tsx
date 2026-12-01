import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ShareBar } from "./ShareBar";

describe("ShareBar (handoff §11U ShareBar fills)", () => {
  it("is one image named by the three shares", () => {
    render(<ShareBar person={46_322} orgOnly={691} unattributed={1_197} />);
    expect(screen.getByRole("img").getAttribute("aria-label")).toBe("96.1% to a person, 1.4% org only, 2.5% unattributed");
  });

  it("draws only the non-zero parts, each flexed by its count", () => {
    const { container } = render(<ShareBar person={31_180} orgOnly={0} unattributed={24} height={8} width={180} />);
    const parts = [...container.querySelectorAll<HTMLElement>(".share-part")];
    expect(parts.map((p) => p.className.match(/share-(person|org|unattributed)\b/)?.[1])).toEqual(["person", "unattributed"]);
    expect(parts.map((p) => p.style.flexGrow)).toEqual(["31180", "24"]);
    expect(screen.getByRole("img").style.height).toBe("8px");
    expect(screen.getByRole("img").style.width).toBe("180px");
  });

  it("all to a person is one ink part", () => {
    const { container } = render(<ShareBar person={48_210} orgOnly={0} unattributed={0} />);
    expect(container.querySelectorAll(".share-part")).toHaveLength(1);
    expect(container.querySelector(".share-person")).not.toBeNull();
  });

  it("no traffic: an empty track, said as such", () => {
    const { container } = render(<ShareBar person={0} orgOnly={0} unattributed={0} />);
    expect(screen.getByRole("img").getAttribute("aria-label")).toBe("no model calls");
    expect(container.querySelectorAll(".share-part")).toHaveLength(0);
  });
});
