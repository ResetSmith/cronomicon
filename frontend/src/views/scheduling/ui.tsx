// Shared presentational helpers for the Schedule hub tabs (Inventory / Upcoming
// / Builder). Token-bearing styles are functions so they re-read the mutable `c`
// palette on each render (theme toggle); see theme.ts.
import { c } from "../../theme";
import { fmtStamp } from "../../utils/datetime";


// WindowNote renders a schedule's activation window (AW-13) as a short
// supporting line — "starts Aug 5, 17:00" / "ended Sep 1, 00:00" — beneath the
// state chip, so an operator can tell WHEN a pending entry begins without
// opening the editor. Returns null for an unbounded entry.
export function WindowNote({ startAt, endAt }: { startAt?: string | null; endAt?: string | null }) {
  if (!startAt && !endAt) return null;
  const now = Date.now();
  const parts: string[] = [];
  if (startAt) {
    const started = Date.parse(startAt) <= now;
    parts.push(`${started ? "since" : "starts"} ${fmtStamp(startAt)}`);
  }
  if (endAt) {
    const ended = Date.parse(endAt) < now;
    parts.push(`${ended ? "ended" : "until"} ${fmtStamp(endAt)}`);
  }
  return <span style={{ fontSize: c.fontXs, color: c.textMuted }}>{parts.join(" · ")}</span>;
}

// OwnerBadge tags a schedule row as belonging to a job or a workflow. Kind, not
// state, so it takes the tag shape — the pill is reserved for status (VU-17).
export function OwnerBadge({ kind }: { kind?: string }) {
  const isWf = kind === "workflow";
  const tone = isWf ? c.info : c.primary;
  return (
    <span
      style={{
        fontSize: c.fontXs,
        fontWeight: 600,
        padding: "2px 7px",
        borderRadius: c.radiusChip,
        background: `${tone}1a`,
        color: tone,
        border: `1px solid ${tone}30`,
        textTransform: "uppercase",
        letterSpacing: 0.3,
      }}
    >
      {isWf ? "workflow" : "job"}
    </span>
  );
}

// StateBadge renders enabled/paused/disabled state from the inventory flags. This
// is the row's status, so it is the pill — the one shape allowed to pop (VU-17),
// which is also what keeps it distinct from the OwnerBadge tag beside it.
// StateBadge collapses a schedule entry's runtime state into one chip.
//
// Definition-level state wins: a paused or disabled definition silences every
// entry regardless of its activation window, so those labels take precedence.
// Only when the definition is live does the window (AW-13) get to speak —
// "pending" before it opens, "expired" after it closes.
export function StateBadge({
  enabled,
  paused,
  windowState,
}: {
  enabled?: boolean;
  paused?: boolean;
  windowState?: string | null;
}) {
  const [label, tone] = paused
    ? ["paused", c.warning]
    : !enabled
      ? ["disabled", c.textMuted]
      : windowState === "pending"
        ? ["pending", c.info]
        : windowState === "expired"
          ? ["expired", c.textMuted]
          : ["active", c.success];
  return (
    <span
      style={{
        fontSize: c.fontXs,
        fontWeight: 600,
        padding: "2px 8px",
        borderRadius: c.radiusPill,
        background: `${tone}18`,
        color: tone,
        border: `1px solid ${tone}40`,
      }}
    >
      {label}
    </span>
  );
}

export const label = (): React.CSSProperties => ({
  display: "block",
  fontSize: c.fontXs,
  fontFamily: c.sansCond,
  fontWeight: 600,
  color: c.textMuted,
  textTransform: "uppercase",
  letterSpacing: 0.7,
  marginBottom: 6,
});
export const input = (): React.CSSProperties => ({
  width: "100%",
  boxSizing: "border-box",
  border: `1px solid ${c.borderStrong}`,
  borderRadius: c.radiusChip,
  padding: "8px 12px",
  fontSize: c.fontSm,
  background: c.panelInput,
  color: c.text,
  fontFamily: "inherit",
  outline: "none",
  marginBottom: 14,
});
export const banner = (color: string): React.CSSProperties => ({
  padding: "10px 14px",
  borderRadius: c.radiusSurface,
  border: `1px solid ${color}50`,
  background: `${color}14`,
  color,
  fontSize: c.fontSm,
  lineHeight: 1.5,
});
export const th = (): React.CSSProperties => ({
  padding: "10px 14px",
  fontFamily: c.sansCond,
  fontWeight: 600,
  fontSize: c.fontXs,
  textTransform: "uppercase",
  letterSpacing: 0.7,
  textAlign: "left",
  whiteSpace: "nowrap",
});
export const td: React.CSSProperties = { padding: "10px 14px" };
