import type { Meta, StoryObj } from "@storybook/react";
import { DeltaPts } from "./DeltaPts";

const meta = { title: "Components/Attribution/DeltaPts", component: DeltaPts, parameters: { layout: "padded" }, args: { range: "14d" } } satisfies Meta<typeof DeltaPts>;
export default meta;
type Story = StoryObj<typeof meta>;

/** A drop of 1.0 pt or more: the points in --danger at 600. */
export const Drop: Story = { args: { current: 96.0838, previous: 99.1 } };
export const SmallDrop: Story = { args: { current: 99.21, previous: 99.3 } };
/** Any rise is muted. */
export const Rise: Story = { args: { current: 90.67, previous: 90.6 } };
export const Same: Story = { args: { current: 100, previous: 100 } };
export const NoPrevious: Story = { args: { current: 96.1, previous: null } };
/** No traffic in this range. */
export const Empty: Story = { args: { current: null, previous: 99.1 } };
