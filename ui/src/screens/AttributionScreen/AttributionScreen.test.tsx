import { composeStories } from "@storybook/react";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import noDirectory from "../../api/samples/attribution/noDirectory";
import filtered from "../../api/samples/attribution/filtered";
import partial from "../../api/samples/attribution/partial";
import { TooltipProvider } from "../../components/Tooltip/Tooltip";
import { breakdownOf, typeOptions, unconfiguredDirectories } from "./AttributionScreen";
import * as stories from "./AttributionScreen.stories";

const { Partial, NoDirectory, Complete, Empty, Error: Failed, NoMatch, Drawer, Filtered } = composeStories(stories);

const draw = async (Story: React.ComponentType) => {
  let c: HTMLElement | undefined;
  await act(async () => {
    c = render(
      <TooltipProvider>
        <Story />
      </TooltipProvider>,
    ).container;
  });
  return c as HTMLElement;
};

describe("AttributionScreen (handoff §11U, §11V)", () => {
  it("every row opens its credential's drawer, with or without sessions; none is a link (§11V.1)", async () => {
    const opened: string[] = [];
    const c = await draw(() => <Partial onOpenCredential={(r) => opened.push(r.credentialId)} />);
    const rows = [...c.querySelectorAll(".unresolved-row")];
    expect(rows).toHaveLength(partial.data.unresolved.rows.length);
    rows.forEach((row) => {
      expect(row.getAttribute("href")).toBeNull();
      fireEvent.click(row);
    });
    expect(opened).toEqual(partial.data.unresolved.rows.map((r) => r.credentialId));
  });

  it("the open drawer: a dialog over the page, its row selected, its links to Work and All requests (§11V.1, §11V.12)", async () => {
    const c = await draw(Drawer);
    const dialog = screen.getByRole("dialog");
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(document.activeElement?.tagName).toBe("H2");
    const id = dialog.getAttribute("aria-label")?.replace("Credential ", "");
    expect(c.querySelector('.unresolved-row[aria-selected="true"]')?.textContent).toContain(id);
    const links = [...dialog.querySelectorAll("a")].map((a) => a.getAttribute("href"));
    expect(links.some((h) => h?.includes("tab=work"))).toBe(true);
    expect(links.some((h) => h?.includes("tab=requests"))).toBe(true);
  });

  it("the list filtered to a provider and type: its chip, and `N of M` (§11V.7)", async () => {
    const c = await draw(Filtered);
    expect(c.textContent).toContain("Anthropic · API key");
    expect(screen.getByRole("button", { name: /Remove filter/ })).toBeTruthy();
    const every = filtered.data.byProvider.reduce((n, p) => n + p.credentialTypes.reduce((m, t) => m + t.unresolvedCredentials, 0), 0);
    expect(c.textContent).toContain(`${filtered.data.unresolved.total} of ${every}`);
  });

  it("the Type menu lists each provider's types with credentials without a person, in the breakdown's order (§11V.7)", () => {
    const opts = typeOptions(partial.data.byProvider);
    expect(opts.every((o) => o.count > 0)).toBe(true);
    expect(opts.map((o) => o.provider)).toEqual([...opts.map((o) => o.provider)].sort((a, b) => (a === b ? 0 : a === "anthropic" ? -1 : 1)));
  });

  it("All has no previous range: no delta (§11V.8)", async () => {
    const c = await draw(() => <Partial window={{ value: "all", onChange: () => undefined }} />);
    expect(c.textContent).not.toContain("vs previous");
    const d = await draw(Partial);
    expect(d.textContent).toContain("vs previous 14d");
  });

  it("names a provider in the DirectoryNotice only with API-key traffic and no admin directory", async () => {
    expect(unconfiguredDirectories(noDirectory.data)).toEqual(["anthropic"]);
    expect(unconfiguredDirectories(partial.data)).toEqual([]);
    const c = await draw(NoDirectory);
    expect(c.textContent).toContain("Admin directory not configured · Anthropic");
  });

  it("maps the API's breakdown onto the components' counts", () => {
    const [anthropic] = breakdownOf(partial.data.byProvider);
    expect(anthropic?.counts.person).toBe(partial.data.byProvider[0]?.attributedToPerson);
    expect(anthropic?.types[0]?.type).toBe("claude_code_sign_in");
  });

  it("every model call named: the allAttributed state in the list's place", async () => {
    const c = await draw(Complete);
    expect(c.textContent).toContain("Every credential has a name");
  });

  it("no model calls: no breakdown or list, and Show all time", async () => {
    const c = await draw(Empty);
    expect(c.textContent).toContain("No model calls in this range");
    expect(screen.getByRole("button", { name: "Show all time" })).toBeTruthy();
    expect(c.textContent).not.toContain("By provider and credential type");
  });

  it("filters that match nothing: the unresolvedNoMatch state, with Clear filters", async () => {
    const c = await draw(NoMatch);
    expect(c.textContent).toContain("No credentials match");
    expect(screen.getByRole("button", { name: "Clear filters" })).toBeTruthy();
  });

  it("a failed first load: the error's message and query id, Retry", async () => {
    const c = await draw(Failed);
    expect(c.textContent).toContain("Couldn’t load attribution");
    expect(c.textContent).toContain("q_sample");
  });
});
