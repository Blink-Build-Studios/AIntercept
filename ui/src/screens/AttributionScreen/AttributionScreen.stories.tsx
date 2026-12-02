import type { Meta, StoryObj } from "@storybook/react";
import { fn } from "@storybook/test";
import complete from "../../api/samples/attribution/complete";
import empty from "../../api/samples/attribution/empty";
import error from "../../api/samples/attribution/error";
import long from "../../api/samples/attribution/long";
import noDirectory from "../../api/samples/attribution/noDirectory";
import partial from "../../api/samples/attribution/partial";
import credentialWithSessions from "../../api/samples/attribution_credential/withSessions";
import filtered from "../../api/samples/attribution/filtered";
import { readyRegion } from "../../lib/region";
import { AttributionScreen, type AttributionScreenProps } from "./AttributionScreen";

const now = partial.meta.asOf;
const base: AttributionScreenProps = {
  window: { value: "14d", onChange: fn() },
  range: { from: partial.meta.from ?? undefined, to: now },
  updated: { at: new Date(Date.parse(now) - 4_000).toISOString(), now },
  data: readyRegion(partial),
  onRetry: fn(),
  filters: { reason: null, provider: null, type: null, q: "" },
  onReason: fn(),
  onQuery: fn(),
  onScope: fn(),
  onClearScope: fn(),
  onClearFilters: fn(),
  onPage: fn(),
  scopeHref: (provider, type) => `/attribution?provider=${provider}${type ? `&type=${type}` : ""}#unresolved`,
  onOpenCredential: fn(),
  onShowAllTime: fn(),
  directoryHelpHref: "#",
  peopleHref: "/people",
  now,
};

const meta = { title: "Screens/AttributionScreen", component: AttributionScreen, parameters: { layout: "fullscreen" }, args: base } satisfies Meta<typeof AttributionScreen>;
export default meta;
type Story = StoryObj<typeof meta>;

/** The default board: most model calls named, the rest by every reason. */
export const Partial: Story = {};
/** 1,204 credentials without a person: the first page of 20. */
export const Long: Story = { args: { data: readyRegion(long) } };
/** No Anthropic admin key: API keys are named by organization only. */
export const NoDirectory: Story = { args: { data: readyRegion(noDirectory) } };
/** Every model call named. */
export const Complete: Story = { args: { data: readyRegion(complete) } };
/** No model calls in the range. */
export const Empty: Story = { args: { data: readyRegion(empty) } };
export const Loading: Story = { args: { data: { status: "loading", data: undefined } } };
/** The first load failed: the error's message and query id, Retry. */
export const Error: Story = { args: { data: { status: "error", data: undefined, error: { message: error.error.message, queryId: error.error.queryId } } } };
/** A poll failed after the data loaded: the banner, and the data stays. */
export const RefreshFailed: Story = {
  args: {
    updated: { at: new Date(Date.parse(now) - 30_000).toISOString(), failed: true, now },
    banner: { kind: "refreshFailed", since: new Date(Date.parse(now) - 30_000).toISOString(), retryInS: 10, onRetry: fn(), now: new Date(now) },
    data: { status: "error", data: partial, error: { message: "Query failed", queryId: "q_sample" } },
  },
};
/** The list filtered to a reason that nothing matches. */
export const NoMatch: Story = {
  args: {
    filters: { reason: "refused", provider: "openai", type: null, q: "b812" },
    data: readyRegion({ ...partial, data: { ...partial.data, unresolved: { ...partial.data.unresolved, total: 0, rows: [] } } }),
  },
};
/** A row's credential drawer open (AttributionDrawer, §11V.1): the refused inference-only token, two sessions. */
export const Drawer: Story = {
  args: { drawer: { row: credentialWithSessions.data, detail: readyRegion(credentialWithSessions), onRetry: fn(), onClose: fn() } },
};
/** The list filtered to a provider and type (AttributionFiltered, §11V.7): the Type menu's choice as a chip, `1 of 10`. */
export const Filtered: Story = { args: { data: readyRegion(filtered), filters: { reason: null, provider: "anthropic", type: "api_key", q: "" } } };
