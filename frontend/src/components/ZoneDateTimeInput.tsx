import { useEffect, useState, type CSSProperties } from "react";
import { c } from "../theme";
import { useTime } from "../timezone-context";
import { appZoneLocalToISO, appZoneName, isoToAppZoneLocal } from "../utils/datetime";

// 2.7.2 (F7, UN-Q3) — the one date-and-time input. A `datetime-local` speaks
// a wall clock with no zone; this one reads and writes it in the APPLICATION's
// timezone, the zone every time on screen is drawn in and the scheduler fires
// in, and names that zone beside the field. Before 2.7.2 five pickers read
// the BROWSER's wall clock (run later for a job and a workflow, a schedule's
// window, a token's expiry, Activity's range) and one the app's (the
// installation freeze), so the same digits meant different moments on
// different screens.
//
// The value in and out is an absolute instant (ISO, UTC) or null for none.
// The typed text is kept while it is being typed (a half-entered value is not
// wiped), re-read from the value when the value or the zone changes, and
// again when the field loses focus (the review of phase 5): a parent that
// keeps its instant when the field is cleared shows that instant again, and a
// wall time inside a daylight-saving gap shows the time it became. The year
// is capped at four digits (max), which the converter needs.
//
// What the field cannot follow: the browser draws the picker itself, in its
// own locale, so a 12-hour picker may sit beside a 24-hour clock. The digits
// it collects are still read in the app zone.
export function ZoneDateTimeInput({
  value,
  onChange,
  id,
  ariaLabel,
  disabled,
  showZone = true,
  style,
}: {
  value: string | null | undefined;
  onChange: (iso: string | null) => void;
  id?: string;
  ariaLabel?: string;
  disabled?: boolean;
  /** The zone's name beside the field; off where the label already says it. */
  showZone?: boolean;
  style?: CSSProperties;
}) {
  const { zone } = useTime();
  const [text, setText] = useState(() => (value ? isoToAppZoneLocal(value) : ""));
  // Follow the value (and the zone) when they change from outside; leave the
  // text alone when it already names the value (it is what the person typed).
  useEffect(() => {
    const named = text ? appZoneLocalToISO(text) : null;
    if ((named ?? null) !== (value ?? null)) setText(value ? isoToAppZoneLocal(value) : "");
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [value, zone]);
  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 6 }}>
      <input
        id={id}
        type="datetime-local"
        aria-label={ariaLabel}
        value={text}
        max="9999-12-31T23:59"
        disabled={disabled}
        onBlur={() => {
          const want = value ? isoToAppZoneLocal(value) : "";
          if (text !== want) setText(want);
        }}
        onChange={(e) => {
          const v = e.target.value;
          setText(v);
          onChange(v ? appZoneLocalToISO(v) : null);
        }}
        style={{
          background: c.panelInput,
          color: c.text,
          border: `1px solid ${c.borderStrong}`,
          borderRadius: c.radiusChip,
          padding: "6px 8px",
          fontSize: c.fontSm,
          fontFamily: "inherit",
          width: 210,
          ...style,
        }}
      />
      {showZone && <span style={{ fontSize: c.fontXs, color: c.textMuted, whiteSpace: "nowrap" }}>{appZoneName()}</span>}
    </span>
  );
}
