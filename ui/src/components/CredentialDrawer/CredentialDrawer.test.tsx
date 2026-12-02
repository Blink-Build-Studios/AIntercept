import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { DRAWER_NO_SESSIONS, DRAWER_NO_SESSIONS_DETAIL, DRAWER_WITH_SESSIONS, DRAWER_WITH_SESSIONS_DETAIL, NOW, ROW_OTHER_NO_CREDENTIAL } from "../AttributionHeadline/specimens";
import { TooltipProvider } from "../Tooltip/Tooltip";
import { CredentialDrawer } from "./CredentialDrawer";

const draw = (ui: React.ReactElement) => render(<TooltipProvider>{ui}</TooltipProvider>).container;

describe("CredentialDrawer (handoff §11V.1)", () => {
  it("with sessions: Work · N sessions and All requests · N, by the credential's id", () => {
    draw(<CredentialDrawer row={DRAWER_WITH_SESSIONS} detail={DRAWER_WITH_SESSIONS_DETAIL} directoryConfigured now={NOW} onClose={() => undefined} />);
    const work = screen.getByRole("link", { name: "Work · 37 sessions ›" });
    expect(work.getAttribute("href")).toContain(`credential=${DRAWER_WITH_SESSIONS.credentialId}`);
    expect(work.getAttribute("href")).toContain("tab=work");
    expect(screen.getByRole("link", { name: "All requests · 1,140 ›" }).getAttribute("href")).toContain("tab=requests");
  });

  it("no sessions: All requests alone, and why", () => {
    const c = draw(<CredentialDrawer row={DRAWER_NO_SESSIONS} detail={DRAWER_NO_SESSIONS_DETAIL} directoryConfigured now={NOW} onClose={() => undefined} />);
    expect(screen.queryByRole("link", { name: /^Work/ })).toBeNull();
    expect(screen.getByRole("link", { name: "All requests · 236 ›" })).toBeTruthy();
    expect(c.textContent).toContain("No sessions: this credential’s calls");
  });

  it("lists its lookups and draws its calls by day, labelled for a screen reader, with no native title", () => {
    const c = draw(<CredentialDrawer row={DRAWER_WITH_SESSIONS} detail={DRAWER_WITH_SESSIONS_DETAIL} directoryConfigured now={NOW} onClose={() => undefined} />);
    expect(c.textContent).toContain("refused · 403");
    expect(screen.getByRole("img", { name: "982 calls over 14 days" })).toBeTruthy();
    expect(c.querySelectorAll(".credential-bar")).toHaveLength(14);
    expect(c.querySelector("[title]")).toBeNull();
  });

  it("the calls with no credential: `no credential` in the hint's place", () => {
    draw(<CredentialDrawer row={ROW_OTHER_NO_CREDENTIAL} detail={{ callsByDay: [], lookups: [] }} directoryConfigured now={NOW} onClose={() => undefined} />);
    expect(screen.getByRole("heading", { name: "no credential" })).toBeTruthy();
  });

  it("while loading, the row's facts are drawn; a failed detail shows its error and Retry", () => {
    let retried = 0;
    const c = draw(
      <CredentialDrawer row={DRAWER_WITH_SESSIONS} error={{ message: "Query failed", queryId: "q_sample", onRetry: () => retried++ }} directoryConfigured now={NOW} onClose={() => undefined} />,
    );
    expect(c.textContent).toContain(DRAWER_WITH_SESSIONS.keyHint ?? "");
    act(() => void fireEvent.click(screen.getByRole("button", { name: /Retry/ })));
    expect(retried).toBe(1);
  });

  it("modal: focus moves to its heading, Esc closes, and focus returns to the row that opened it", () => {
    const opener = document.createElement("button");
    document.body.appendChild(opener);
    opener.focus();
    let closed = 0;
    const r = render(
      <TooltipProvider>
        <CredentialDrawer row={DRAWER_WITH_SESSIONS} detail={DRAWER_WITH_SESSIONS_DETAIL} directoryConfigured now={NOW} onClose={() => closed++} modal />
      </TooltipProvider>,
    );
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: DRAWER_WITH_SESSIONS.keyHint ?? "" }));
    fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
    expect(closed).toBe(1);
    r.unmount();
    expect(document.activeElement).toBe(opener);
    opener.remove();
  });

  it("modal: Tab from the last control wraps to the first", () => {
    draw(<CredentialDrawer row={DRAWER_WITH_SESSIONS} detail={DRAWER_WITH_SESSIONS_DETAIL} directoryConfigured now={NOW} onClose={() => undefined} modal />);
    const last = screen.getByRole("link", { name: /All requests/ });
    last.focus();
    fireEvent.keyDown(last, { key: "Tab" });
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Close" }));
  });
});
