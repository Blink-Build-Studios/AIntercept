import "../Chip/Chip.css";
import "./FilterChip.css";

export type FilterChipProps = {
  /** Plain words; shown in micro caps. */
  label: string;
  /** Removes the filter. Without it the chip is a static reminder (an empty state's "active filters"). */
  onRemove?: () => void;
  /** The remove button's accessible name, e.g. "Remove filter: not captured". */
  removeLabel?: string;
  /**
   * `danger` (the default): the not-captured filter. `neutral`: any other filter set from elsewhere
   * (the attribution list's provider and type, §11U), where --danger is reserved for the delta.
   */
  tone?: "danger" | "neutral";
  /** Pins the remove button's hover or focus state for stories. */
  "data-force"?: "hover" | "focus";
};

const TONE = { danger: "border-danger text-danger", neutral: "border-line-strong text-ink" };

/**
 * An active filter set from elsewhere (the coverage line, a +N stat, the
 * timeline's hatch), shown after the filter input until it's removed (handoff
 * §11E.2). Danger tone for calls the proxy didn't capture; neutral for the rest.
 */
export function FilterChip({ label, onRemove, removeLabel, tone = "danger", ...rest }: FilterChipProps) {
  return (
    <span className={`chip filter-chip rounded-sm border bg-surface-raised ${TONE[tone]} ${onRemove ? "filter-chip-removable" : ""}`}>
      {label.toUpperCase()}
      {onRemove && (
        <button type="button" className="filter-chip-remove text-ink" aria-label={removeLabel ?? `Remove filter: ${label}`} onClick={onRemove} data-force={rest["data-force"]}>
          ×
        </button>
      )}
    </span>
  );
}
