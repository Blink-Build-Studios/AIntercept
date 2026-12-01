import type { Meta, StoryObj } from "@storybook/react";
import { fn } from "@storybook/test";
import { allAttributedBody, unresolvedNoMatchBody } from "../../lib/attribution";
import { DIRECTORIES, LONG_PAGE, LONG_TOTAL, NOW, ROWS } from "../AttributionHeadline/specimens";
import { Button } from "../Button/Button";
import { EmptyState } from "../EmptyState/EmptyState";
import { UnresolvedTable } from "./UnresolvedTable";

const meta = {
  title: "Components/Attribution/UnresolvedTable",
  component: UnresolvedTable,
  parameters: { layout: "padded" },
  args: { rows: ROWS, total: ROWS.length, page: 1, sort: "modelCalls", directories: DIRECTORIES, onPage: fn(), now: NOW },
  decorators: [(Story) => <div style={{ width: 1344 }}>{Story()}</div>],
} satisfies Meta<typeof UnresolvedTable>;
export default meta;
type Story = StoryObj<typeof meta>;

/** One row per reason, by model calls; all on one page. */
export const Default: Story = {};
export const Loading: Story = { args: { rows: [], total: 0, loading: true } };
/** 1,204 credentials: 20 a page. */
export const Long: Story = { args: { rows: LONG_PAGE, total: LONG_TOTAL } };
/** Page 2 loading: the buttons wait, the rows stay. */
export const PageLoading: Story = { args: { rows: LONG_PAGE, total: LONG_TOTAL, page: 2, pageLoading: true } };
/** Every credential has a name. */
export const AllAttributed: Story = {
  args: { rows: [], total: 0, empty: <EmptyState title="Every credential has a name" body={allAttributedBody(48_210)} /> },
};
/** The filters match nothing. */
export const NoMatch: Story = {
  args: { rows: [], total: 0, empty: <EmptyState title="No credentials match" body={unresolvedNoMatchBody({ q: "b812", reason: "refused" })} actions={<Button>Clear filters</Button>} /> },
};
