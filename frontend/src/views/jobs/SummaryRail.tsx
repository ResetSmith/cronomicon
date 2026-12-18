import { c } from "../../theme";
import type { SummaryRow } from "./runSummary";

// The rail's renderer (2.7.0 deferred item 4), shared by the Run dialog's
// "This run" rail and the job composer's summary. Both builders return DATA
// (buildRunSummary, buildJobSummary); this draws it. Read the theme at render
// time only: a module-level style freezes the load-time palette.

export type SummaryGroupView = { key: string; title: string; rows: SummaryRow[] };

export function SummaryRowView({ row: r }: { row: SummaryRow }) {
  // The border is what makes "changed" pop against "stated" — one accent axis,
  // as the recap sentence already uses. A quiet row renders flat: a rail where
  // every row is a card is a rail where nothing stands out.
  const accented = r.accent !== undefined;
  const tone = r.accent === "info" ? c.info : c.warning;
  return (
    <div
      style={
        accented
          ? { padding: "6px 8px", background: c.panel2, border: `1px solid ${c.border}`, borderRadius: c.radiusSurface }
          : { padding: "2px 0" }
      }
    >
      {(r.label !== "" || r.note) && (
        <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, fontWeight: 600, color: accented ? tone : c.textMuted, textTransform: "uppercase", letterSpacing: 0.7 }}>
          {r.label}
          {r.note && (
            <span style={{ color: accented ? tone : c.textMuted, opacity: accented ? 0.85 : 1, fontWeight: 500 }}>
              {r.label !== "" ? " · " : ""}
              {r.note}
            </span>
          )}
        </div>
      )}
      {/* title carries the untruncated value — the builders cap the display
          at 64 chars for a 300px column, and the full string is the thing an
          operator may actually need to read back. */}
      <div title={r.value} style={{ fontSize: c.fontXs, color: accented ? c.text : c.textSec, fontFamily: c.mono, wordBreak: "break-word" }}>
        {r.value}
      </div>
      {/* The itemization line — quieter than the value it expands on, so
          "2 groups" stays the headline and the names read as its footnote. */}
      {r.detail && (
        <div title={r.detail} style={{ fontSize: c.fontXs, color: c.textMuted, fontFamily: c.mono, wordBreak: "break-word" }}>
          {r.detail}
        </div>
      )}
    </div>
  );
}

export function SummaryGroups({ groups }: { groups: SummaryGroupView[] }) {
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
      {groups.map((g) => (
        <div key={g.key} style={{ display: "flex", flexDirection: "column", gap: 4 }}>
          <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, fontWeight: 600, color: c.textMuted, textTransform: "uppercase", letterSpacing: 0.7, opacity: 0.75 }}>
            {g.title}
          </div>
          {g.rows.map((r) => (
            <SummaryRowView key={r.key} row={r} />
          ))}
        </div>
      ))}
    </div>
  );
}
