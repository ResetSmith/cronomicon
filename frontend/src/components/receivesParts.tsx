import type { CSSProperties, ReactNode } from "react";
import { c } from "../theme";
import { inputStyle } from "./ui";

// The pieces the lists of what a script receives share (2.6.3): the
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
