import type { CSSProperties, ReactNode } from "react";
import { c } from "../theme";
import { inputStyle } from "./ui";
import { byCount } from "../utils/words";

// The pieces the lists of what a script receives share (2.7.0): the
// composer's (views/jobs/ScriptReceives.tsx), the Run dialog's
// (views/jobs/RunReceives.tsx) and the Scripts page's (ReferenceBindingsEditor).
// One copy, so they cannot drift into several looks for one idea.

export function KindTag({ children, title }: { children: ReactNode; title?: string }) {
  return (
    <span
      title={title}
      style={{ fontSize: c.fontXs, color: c.textSec, border: `1px solid ${c.border}`, borderRadius: c.radiusChip, padding: "0 6px", whiteSpace: "nowrap", flexShrink: 0 }}
    >
      {children}
    </span>
  );
}

// One row of a list that is not a stored reference (those are ReferenceRow's,
// with their verdicts): the same line, dot and anchored × so the list reads as one.
export const rowStyle = (): CSSProperties => ({
  display: "flex",
  alignItems: "center",
  flexWrap: "wrap",
  gap: 8,
  position: "relative",
  paddingRight: 22,
  paddingTop: 3,
  paddingBottom: 3,
  fontSize: c.fontSm,
  lineHeight: 1.4,
});
export const dot = (color: string): CSSProperties => ({ width: 7, height: 7, borderRadius: "50%", background: color, flexShrink: 0 });
export const cell = (): CSSProperties => ({ ...inputStyle(), padding: "3px 8px", fontFamily: c.mono, fontSize: c.fontSm, background: c.panel2 });

export function RemoveBtn({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <button
      type="button"
      onClick={onClick}
      title={label}
      aria-label={label}
      style={{ position: "absolute", top: 2, right: 0, border: "none", background: "transparent", color: c.textMuted, cursor: "pointer", fontSize: c.fontBody, lineHeight: 1, padding: "0 2px" }}
    >
      ×
    </button>
  );
}

// What a reference's kind is called in either list, with what it means.
export function refKindTag(kind: string): ReactNode {
  return kind === "secret" ? (
    <KindTag title="A secret stored under Env Vars. Its value is handed to the run and masked in the run's log.">Stored secret</KindTag>
  ) : kind === "key" ? (
    <KindTag title="A stored SSH key, written to a file for the run. The name holds the file's path, not the key.">SSH key file</KindTag>
  ) : (
    <KindTag title="A variable stored under Env Vars. Its value is handed to the run and is visible in the run's log.">Stored variable</KindTag>
  );
}

// 2.7.0 — what a job's schedules hand to the runs they start. A schedule's
// values replace the job's fixed value of the same name on that schedule's
// runs (envmerge: the job's, then the firing schedule's, then the run's own),
// and a run started by hand takes none. The composer's list and the job's
// panel show them read-only beside the fixed values, so a job that reads
// MODE=safe and whose nightly schedule hands MODE=fast says so.
export interface ScheduleValue {
  /** The schedule's name (a bound schedule's, or the job's own inline one). */
  schedule: string;
  name: string;
  value: string;
  /** An inline schedule: its values are edited under When it runs. */
  inline?: boolean;
}

/** The schedules that set `name`, in order and without repeats. */
export function schedulesSetting(name: string, values: ScheduleValue[]): string[] {
  return [...new Set(values.filter((v) => v.name === name).map((v) => v.schedule))];
}

export function replacedByNote(name: string, values: ScheduleValue[]): ReactNode {
  const by = schedulesSetting(name, values);
  if (by.length === 0) return null;
  return (
    <span style={{ fontSize: c.fontXs, color: c.textSec }}>
      replaced by {byCount(by.length, "schedule", "schedules")} {by.join(", ")} on {byCount(by.length, "its", "their")} runs
    </span>
  );
}

export function ScheduleValueRow({ v, fixedNames, editHint }: { v: ScheduleValue; fixedNames: string[]; editHint?: boolean }) {
  return (
    <li style={{ ...rowStyle(), paddingRight: 0 }}>
      <span aria-hidden style={dot(c.textMuted)} />
      <span style={{ fontFamily: c.mono, color: c.text }}>{v.name}</span>
      <span aria-hidden style={{ color: c.textMuted }}>=</span>
      <span style={{ fontFamily: c.mono, color: c.textSec, overflowWrap: "anywhere" }}>{v.value === "" ? <em>empty</em> : v.value}</span>
      <KindTag title="Handed to the runs this schedule starts, and only those. Plaintext: visible in run logs. A run started by hand takes none.">
        From a schedule
      </KindTag>
      <span style={{ fontSize: c.fontXs, color: c.textSec }}>
        schedule <span style={{ fontFamily: c.mono }}>{v.schedule}</span>, on its runs only
        {fixedNames.includes(v.name) ? "; replaces the job's fixed value" : ""}
        {editHint && v.inline ? "; change it under When it runs" : ""}
      </span>
    </li>
  );
}
