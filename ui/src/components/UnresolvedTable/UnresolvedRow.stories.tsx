import type { Meta, StoryObj } from "@storybook/react";
import type { CSSProperties } from "react";
import {
  NOW,
  ROW_INVALID,
  ROW_NO_DIRECTORY,
  ROW_NO_LOOKUP_ORG_ONLY,
  ROW_NO_LOOKUP_SERVICE_KEY,
  ROW_NO_LOOKUP_WORKER,
  ROW_PENDING,
  ROW_REFUSED,
  ROW_UNEXPECTED,
  ROW_UNREACHABLE,
  ROW_OTHER_NO_CREDENTIAL,
  ROW_OTHER_NOT_RECORDED,
  ROW_OTHER_UNRECOGNIZED,
} from "../AttributionHeadline/specimens";
import { columnVars } from "../DataTable/DataTable";
import { UNRESOLVED_COLUMNS, UNRESOLVED_MIN_WIDTH } from "./UnresolvedTable";
import { UnresolvedRow } from "./UnresolvedRow";

const meta = {
  title: "Components/Attribution/UnresolvedRow",
  component: UnresolvedRow,
  parameters: { layout: "padded" },
  decorators: [
    (Story) => (
      <div role="table" aria-label="Credentials without a person" className="dt-grid" style={{ width: 1344, ...columnVars(UNRESOLVED_COLUMNS), "--dt-min-width": `${UNRESOLVED_MIN_WIDTH}px` } as CSSProperties}>
        {Story()}
      </div>
    ),
  ],
  args: { now: NOW, directoryConfigured: true },
} satisfies Meta<typeof UnresolvedRow>;
export default meta;
type Story = StoryObj<typeof meta>;

/** One row per reason, as CompAttribution draws them. */
export const Refused: Story = { args: { row: ROW_REFUSED } };
export const NoLookupWorker: Story = { args: { row: ROW_NO_LOOKUP_WORKER } };
export const NoLookupOrgOnly: Story = { args: { row: ROW_NO_LOOKUP_ORG_ONLY } };
export const Unexpected: Story = { args: { row: ROW_UNEXPECTED } };
export const NoLookupServiceKey: Story = { args: { row: ROW_NO_LOOKUP_SERVICE_KEY } };
export const Unreachable: Story = { args: { row: ROW_UNREACHABLE } };
export const Invalid: Story = { args: { row: ROW_INVALID } };
/** First seen a few minutes ago: NEW. */
export const Pending: Story = { args: { row: ROW_PENDING } };
/** The whole row opens the drawer: --surface-raised under the pointer. */
export const Hover: Story = { args: { row: ROW_REFUSED, "data-force": "hover" } };
/** Keyboard focus: the inset ring. */
export const Focus: Story = { args: { row: ROW_REFUSED, "data-force": "focus" } };
/** An Anthropic API key while the admin directory isn't configured. */
export const NoDirectory: Story = { args: { row: ROW_NO_DIRECTORY, directoryConfigured: false } };
/** The type `other` (§11V.9): the calls with no credential (`no credential`, an unknown client)… */
export const OtherNoCredential: Story = { args: { row: ROW_OTHER_NO_CREDENTIAL } };
/** …a kind of credential no lookup knows… */
export const OtherUnrecognized: Story = { args: { row: ROW_OTHER_UNRECOGNIZED } };
/** …and one whose lookup isn't recorded yet. */
export const OtherNotRecorded: Story = { args: { row: ROW_OTHER_NOT_RECORDED } };
/** Its drawer is open. */
export const Selected: Story = { args: { row: ROW_REFUSED, selected: true } };
