import { REASON_LABEL, type Reason } from "../../lib/attribution";
import { Chip } from "../Chip/Chip";

export type ReasonChipProps = { reason: Reason };

/**
 * Why a credential has no person, as a code (handoff §11U, CompAttribution): a neutral Chip in caps,
 * NO LOOKUP · REFUSED · INVALID · UNREACHABLE · UNEXPECTED · PENDING. No colour per reason: the
 * row's sentence carries the meaning.
 */
export function ReasonChip({ reason }: ReasonChipProps) {
  return <Chip>{REASON_LABEL[reason]}</Chip>;
}
