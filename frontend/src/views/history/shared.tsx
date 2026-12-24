import { type CSSProperties, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { c } from "../../theme";
import { Badge, CopyText, EmptyCell, Field as UIField, InlineLoading, statusLabel } from "../../components/ui";
import { runnerLabel } from "../../components/score-model";
import { CriticalChip } from "../../components/Annotation";
import { isFailed } from "../../components/runVocabulary";
import { shortId } from "../../utils/ids";

// ── formatting ──────────────────────────────────────────────────────────────

/** durationMs → "3m 24s" / "12s". */
// fmtDuration re-exported from the shared datetime utils (CC.19).
export { fmtDuration } from "../../utils/datetime";

/** Distinct non-empty values, prefixed with "All" — for filter selects. */
export function uniq(vals: (string | undefined | null)[]): string[] {
  return ["All", ...Array.from(new Set(vals.filter((v): v is string => !!v))).sort()];
}

// ── table styles ─────────────────────────────────────────────────────────────
// th/mono are FUNCTIONS so they re-read the mutable `c` palette on theme toggle
// (theme.ts). th is converged onto the canonical thStyle — condensed uppercase at
// fontXs (VU-7), which is what buys the characters-per-pixel this table's nine
// columns need. `td` captures no tokens, so it stays a const.

export const th = (): CSSProperties => ({
  textAlign: "left",
  padding: "12px 16px",
  fontFamily: c.sansCond,
  fontWeight: 600,
  fontSize: c.fontXs,
  textTransform: "uppercase",
  letterSpacing: 0.7,
  color: c.textMuted,
  borderBottom: `1px solid ${c.border}`,
});

export const td: CSSProperties = { padding: "10px 16px", verticalAlign: "top" };

export const mono = (): CSSProperties => ({
  fontFamily: c.mono,
  fontSize: c.fontXs,
  color: c.textSec,
  // JetBrains Mono is already fixed-pitch, but trace IDs and durations also pass
  // through fallbacks (ui-monospace/monospace) on a cold cache — pin the figures
  // so a live-refreshing column never re-flows (VU-4).
  fontVariantNumeric: "tabular-nums",
});

// shortTrace is utils/ids' shortId (2.7.2 F8), kept under its name here.
export const shortTrace = shortId;

// TraceId renders shortTrace on a single non-wrapping line with a click-to-copy
// affordance (VC.9). The row it sits in is usually clickable, so copy stops
// propagation; the full id lives in the tooltip and the copied value. `color`
// lets callers keep their accent (Jobs uses c.accent; History uses textSec).
export function TraceId({ id, color }: { id?: string | null; color?: string }) {
  if (!id) return <span style={{ color: c.textMuted }}>—</span>;
  // FX-13 — was a bare <span onClick>: no tab stop, no role, no name. CopyText
  // keeps the shortened display and the full id on the clipboard, and makes it a
  // real button. stopPropagation because the row behind it is clickable.
  return (
    <CopyText
      text={id}
      display={shortTrace(id)}
      stopPropagation
      style={{ fontFamily: c.mono, fontSize: c.fontXs, color: color ?? c.textSec, whiteSpace: "nowrap" }}
    />
  );
}

// ── small components ─────────────────────────────────────────────────────────

// History result/status badge — renders the canonical six-state vocabulary
// (V1.1-4): Success · Failed · Warn · Skipped · Running · Paused. Colour + label
// come from the single shared source (components/ui) so every status surface
// reads the same. `running` keeps the pulsing dot.
// 2.7.2 (F3): History's badge IS the kit's Badge (a border for the quiet
// states, the 7px dot, the glow while running), so a Skipped run looks the
// same on Jobs, Recent runs and History. It drew its own: a tinted fill, a
// 6px dot, no glow.
export function StatusBadge({ status }: { status?: string | null }) {
  return <Badge status={status} label={status ? statusLabel(status) : "—"} />;
}

// Runner cell — which runner took a run (LR-50). It stands where the Executor
// badge stood: every run is the runner executor's since 2.3.0, so "Runner" on
// every row said nothing, and the name says where the run's connections came
// from. A run from before 2.3.0 that the in-app SSH executor ran had no runner
// and reads "Server (SSH)". The name is the run's own copy (migration 1280),
// so it stays when the runner is deregistered; a run nobody has claimed shows
// the empty cell.
export function RunnerCell({ executor, runnerName }: { executor?: string | null; runnerName?: string | null }) {
  const label = runnerLabel({ executor, runnerName });
  if (!label) return <EmptyCell />;
  const old = !runnerName;
  return (
    <span
      title={old ? "Ran from the server, by the in-app SSH executor (before v2.3.0)" : `Taken by runner ${label}`}
      style={{
        fontSize: "inherit",
        color: old ? c.textSec : c.text,
        whiteSpace: "nowrap",
        overflow: "hidden",
        textOverflow: "ellipsis",
        display: "block",
      }}
    >
      {label}
    </span>
  );
}

// "Lost" indicator (D6) — a runner-loss failure (status=failure,
// statusReason=runner_lost; the reaper writes queued_reason='runner_lost', which
// the API surfaces as statusReason). Distinguishes a runner-loss failure from a
// normal failure without inventing a new status colour. Renders next to the
// status badge; subtle, consistent with the six-state status vocabulary.
export function LostBadge() {
  return (
    <span
      title="Runner was lost mid-run — this run was reaped and marked failed"
      style={{
        display: "inline-flex",
        alignItems: "center",
        padding: "2px 7px",
        // Chip, not pill: "Lost" qualifies *why* a run failed and is deliberately
        // outside the six-state status vocabulary, so it must not take the status
        // shape sitting next to it (B-3/VU-17).
        borderRadius: c.radiusChip,
        fontSize: c.fontXs,
        fontWeight: 600,
        background: `${c.warning}1a`,
        color: c.warning,
        border: `1px solid ${c.warning}40`,
        whiteSpace: "nowrap",
        letterSpacing: 0.3,
      }}
    >
      Lost
    </span>
  );
}

/** True when a run is a runner-loss failure (D6). */
export function isRunnerLost(status?: string | null, statusReason?: string | null): boolean {
  return isFailed(status) && statusReason === "runner_lost";
}

// "Stopped" indicator (RX-23) — a human ended this run, whatever status it now
// carries. This is not polish. Kill dispositions (RX-4) create a genuinely new
// state: status='success' with killedBy set, which correctly appears under the
// Success filter — so without a marker, "successful runs" silently starts
// including runs an operator stopped, and History gets LESS trustworthy than it
// was before dispositions existed. The badge is what keeps the status filters
// honest once status no longer implies how the run ended.
//
// Chip, not pill, for LostBadge's reason: "stopped by a human" qualifies *how* a
// run reached its status and is deliberately outside the status vocabulary, so
// it must not take the status shape sitting next to it (B-3/VU-17).
export function StoppedBadge({ by }: { by?: string | null }) {
  return (
    <span
      title={by ? `Stopped by ${by}` : "Stopped by an operator"}
      style={{
        display: "inline-flex",
        alignItems: "center",
        padding: "2px 7px",
        borderRadius: c.radiusChip,
        fontSize: c.fontXs,
        fontWeight: 600,
        background: `${c.textSec}1a`,
        color: c.textSec,
        border: `1px solid ${c.textSec}40`,
        whiteSpace: "nowrap",
        letterSpacing: 0.3,
      }}
    >
      Stopped
    </span>
  );
}

/** 2.7.2 — the workflow run a step's run belongs to, opened on its own tab in its agency. */
export function WorkflowRunLink({ run }: { run: { workflowTraceId?: string | null; workflowName?: string | null; ownerAgency?: string | null } }) {
  const q = new URLSearchParams({ tab: "workflow-runs", trace: run.workflowTraceId ?? "" });
  if (run.ownerAgency) q.set("agency", run.ownerAgency);
  return (
    <Link to={`/runs?${q.toString()}`} style={{ color: c.primary, textDecoration: "none" }} title="Open the workflow's run">
      {run.workflowName || "a workflow"}
    </Link>
  );
}

export function SearchInput({ value, onChange, placeholder }: { value: string; onChange: (v: string) => void; placeholder: string }) {
  return (
    <div
      style={{
        display: "inline-flex",
        alignItems: "center",
        gap: 8,
        flex: 1,
        minWidth: 220,
        padding: "7px 12px",
        borderRadius: c.radiusChip,
        border: `1px solid ${c.borderStrong}`,
        background: c.panelInput,
        boxSizing: "border-box",
      }}
    >
      <span style={{ color: c.textMuted, display: "inline-flex", flexShrink: 0 }} aria-hidden>
        <svg width={14} height={14} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={2} strokeLinecap="round" strokeLinejoin="round">
          <circle cx="11" cy="11" r="7" />
          <line x1="21" y1="21" x2="16.65" y2="16.65" />
        </svg>
      </span>
      <input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        style={{
          flex: 1,
          minWidth: 0,
          border: "none",
          outline: "none",
          background: "transparent",
          color: c.text,
          fontSize: c.fontSm,
          fontFamily: c.sans,
        }}
      />
    </div>
  );
}

// FilterSelect now lives in the canonical kit (CC.16); re-exported for the
// history/list views that import it from here.
export { FilterSelect } from "../../components/ui";

export function Loading() {
  return <InlineLoading style={{ padding: "12px 2px" }} />;
}

export function ErrorMsg({ msg }: { msg: string }) {
  return <div style={{ color: c.danger, padding: "12px 2px" }}>Error: {msg}</div>;
}

// VU-14 — `action` carries the empty state's next step (clear the filter, run the
// sync, go to the page that creates the thing). It is optional because some empty
// tables genuinely have no next step: an audit trail with nothing in it is waiting
// on the operator to do something elsewhere, not on a control here.
export function EmptyRow({ colSpan, title, hint, action }: { colSpan: number; title: string; hint?: string; action?: ReactNode }) {
  return (
    <tr>
      <td colSpan={colSpan} style={{ padding: 36, textAlign: "center" }}>
        <div style={{ fontWeight: 600, fontSize: c.fontBody, color: c.text }}>{title}</div>
        {hint && <div style={{ color: c.textSec, fontSize: c.fontSm, marginTop: 4 }}>{hint}</div>}
        {action && <div style={{ marginTop: 12, display: "flex", justifyContent: "center" }}>{action}</div>}
      </td>
    </tr>
  );
}

// Field delegates to the shared components/ui Field (EV-1) rather than being a
// second implementation of it. The adapter keeps History's own call shape
// (`children`, `isMono`) so its ~14 call sites did not have to churn, and passes
// breakAll because these fields carry trace ids and hashes, which must wrap
// anywhere rather than at word boundaries.
export function Field({ label, isMono, children }: { label: string; isMono?: boolean; children: ReactNode }) {
  return <UIField label={label} value={children} mono={isMono} breakAll={isMono} />;
}

/**
 * Where a run's job or workflow is opened (2.5.2 OP-2/OP-3): its row on the
 * Jobs or Workflows page, expanded, in the run's agency when the run says it.
 */
export function definitionHref(kind: "job" | "workflow", uid: string, agency?: string | null): string {
  const q = new URLSearchParams({ [kind]: uid });
  if (agency) q.set("agency", agency);
  return `/${kind === "job" ? "jobs" : "workflows"}?${q.toString()}`;
}

/**
 * RunContact — who to call about a run (2.5.2 OP-2): the job's or workflow's
 * annotation contact, else the agency's (OP-28, marked so), "None set" when
 * neither has one, and the Critical chip.
 */
export function RunContact({ contact, critical, agencyContact }: { contact: string; critical: boolean; agencyContact?: string }) {
  return (
    // A wrapping row: in a narrow cell the chip goes under the name, flush with it.
    <span style={{ display: "inline-flex", flexWrap: "wrap", alignItems: "center", gap: "4px 8px" }}>
      <span>
        {contact ||
          (agencyContact ? (
            <>
              {agencyContact} <span style={{ color: c.textMuted }}>(agency)</span>
            </>
          ) : (
            <span style={{ color: c.textMuted }}>None set</span>
          ))}
      </span>
      {critical && <CriticalChip />}
    </span>
  );
}

// ── pagination (per-tab state — fixes prototype X3) ──────────────────────────
// Relocated to components/ui (PP) so catalog pages don't reach into the history/
// namespace for a pager. Re-exported here unchanged so the History/Workflows tabs'
// existing `from "./shared"` imports keep compiling with no edits.
export { usePager, Pager } from "../../components/ui";

export const filterBar: CSSProperties = {
  display: "flex",
  gap: 10,
  marginBottom: 12,
  alignItems: "center",
  flexWrap: "wrap",
};

/**
 * RunPivotChip — the list is of one run, or of what one run set off, because a
 * link was followed: said, and taken away here (RX-17; on both run tabs since
 * 2.7.2). A filter nobody chose on the page must be visible and reversible.
 */
export function RunPivotChip({ reactedTo, trace, onClear }: { reactedTo?: string; trace?: string; onClear?: () => void }) {
  const [params, setParams] = useSearchParams();
  return (
    <span
      data-testid="reacted-to-chip"
      style={{
        display: "inline-flex",
        alignItems: "center",
        gap: 8,
        padding: "5px 8px 5px 10px",
        borderRadius: c.radiusChip,
        border: `1px solid ${c.border}`,
        background: c.accentBg,
        color: c.text,
        fontSize: c.fontSm,
        whiteSpace: "nowrap",
      }}
    >
      <span style={{ color: c.textSec }}>{reactedTo ? "Triggered by run:" : "Run:"}</span>
      <strong style={{ fontWeight: 600, fontFamily: c.mono }}>{shortId(reactedTo || trace || "")}</strong>
      <button
        onClick={() => {
          const next = new URLSearchParams(params);
          next.delete("reactedTo");
          next.delete("trace");
          setParams(next, { replace: true });
          onClear?.();
        }}
        aria-label="Clear the run pivot"
        title="Show runs from every cause"
        style={{ background: "none", border: "none", color: c.textSec, cursor: "pointer", fontSize: c.fontSm, padding: 0, lineHeight: 1 }}
      >
        ✕
      </button>
    </span>
  );
}
