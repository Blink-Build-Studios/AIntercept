import type { Meta, StoryObj } from "@storybook/react";
import { ReasonChip } from "./ReasonChip";

const meta = { title: "Components/Attribution/ReasonChip", component: ReasonChip, parameters: { layout: "padded" } } satisfies Meta<typeof ReasonChip>;
export default meta;
type Story = StoryObj<typeof meta>;

export const NoLookup: Story = { args: { reason: "no_lookup" } };
export const Refused: Story = { args: { reason: "refused" } };
export const Invalid: Story = { args: { reason: "invalid" } };
export const Unreachable: Story = { args: { reason: "unreachable" } };
export const Unexpected: Story = { args: { reason: "unexpected" } };
export const Pending: Story = { args: { reason: "pending" } };
