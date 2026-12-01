import { composeStories } from "@storybook/react";
import { act, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import noDirectory from "../../api/samples/attribution/noDirectory";
import partial from "../../api/samples/attribution/partial";
import { TooltipProvider } from "../../components/Tooltip/Tooltip";
import { breakdownOf, unconfiguredDirectories } from "./AttributionScreen";
import * as stories from "./AttributionScreen.stories";

const { Partial, NoDirectory, Complete, Empty, Error: Failed, NoMatch } = composeStories(stories);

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

describe("AttributionScreen (handoff §11U)", () => {
  it("links a credential to its traffic only when it has a session to show", async () => {
    const c = await draw(Partial);
    const rows = [...c.querySelectorAll(".unresolved-row")];
    expect(rows).toHaveLength(partial.data.unresolved.rows.length);
    partial.data.unresolved.rows.forEach((r, i) => {
      const link = rows[i]?.getAttribute("href");
      expect(link).toBe(r.sessions > 0 ? `/people/unattributed?credential=${r.credentialId}&tab=sessions` : null);
    });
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
