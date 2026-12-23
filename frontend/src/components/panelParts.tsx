import { useState, type CSSProperties, type ReactNode } from "react";
import { c } from "../theme";
import { Field, InlineLoading, RefreshButton, Section, SectionLook, TagEditor, When, statusLabel, statusTone } from "./ui";
import { DurationChart, finishedRuns, type TrendForm, type TrendRun } from "./RecentRuns";
import { Reason } from "./Reason";
import { fmtDuration } from "../utils/datetime";
import { readChoice, writeChoice } from "../utils/storage";
import { byCount } from "../utils/words";

// 2.7.2 — an expanded row's format, first the job's and then every panel's:
//   a bar (what this is, or whose; then Refresh and the actions),
//   a strip (is it all right: only where the thing HAS a state),
//   then white sheets on the tinted row, one for the setup and one for each
//   list that grows. Headings on a sheet are plain (SectionLook).
// Colour in a panel means a state the server gave. A thing with no state of its
// own (a variable, a schedule, a script) has no strip, and no tint is borrowed
// for it. A sheet holds no box: what was a bordered card in a panel is a part
// of a sheet.
//
// 2.7.2 (the owner) — what is not set, or stands at its default, is compact: a
// section says so on its folded heading (Section's `unset`), a fact joins the
// one "Not set" line (Facts). One size and one style for each thing in a panel:
//   · an action is a small button (Btn small, BtnLink, CopyButton), never a
//     bare link and never full size; "…" only when it opens a dialog;
//   · a section's button does not name the section again ("Edit", not "Edit cap");
//   · a heading is a Section's; a label inside one is a Field's (fieldLabelStyle);
//   · a field that stands beside small buttons is smallControl.
// panel-uniformity.test.ts holds the panels to it.

/** The panel: its parts under one another, their headings plain. */
export function PanelStack({ children, style }: { children: ReactNode; style?: CSSProperties }) {
  return (
    <SectionLook.Provider value="plain">
      <div style={{ display: "flex", flexDirection: "column", gap: 14, fontSize: c.fontSm, ...style }}>{children}</div>
    </SectionLook.Provider>
  );
}

/**
 * The panel's first line: what or whose it is, then Refresh (it leads: it is the safe one, and must not sit beside
 * Delete) and the actions.
 *
 * `also` is for the panels that draw a LIST ROW and fetch nothing of their own (Scopes, the Env Vars tabs, Git Sync):
 * Refresh then reloads the list too. Pass a reload that does not collapse the row, or the button closes the panel it
 * refreshed.
 *
 * It does NOT provide the RefreshScope: that goes at the CALL SITE, around the detail component. Context reaches
 * descendants, so a provider inside a detail's own `return` leaves that component's own useGet calls outside it, and
 * Refresh quietly re-asks for only part of the panel.
 */
export function PanelBar({ children, also, actions }: { children?: ReactNode; also?: () => void; actions?: ReactNode }) {
  return (
    <div style={{ display: "flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
      <span style={{ marginRight: "auto", color: c.textSec, minWidth: 0, overflowWrap: "anywhere" }}>{children}</span>
      <RefreshButton also={also} />
      {actions}
    </div>
  );
}

/** Who owns a definition (DS-2), for the bar: its file, or the app. */
export function OwnerWords({ source, sourcePath }: { source?: string | null; sourcePath?: string | null }) {
  if (source !== "git") return <>Built in the app</>;
  return (
    <>
      Managed in Git{sourcePath && <>: <span style={{ fontFamily: c.mono, color: c.text }}>{sourcePath}</span></>}
    </>
  );
}

/** A white sheet. `columns` lays its SheetColumns side by side, one under the other when narrow. */
export function Sheet({ children, columns = false, style }: { children: ReactNode; columns?: boolean; style?: CSSProperties }) {
  return (
    <div
      style={{
        background: c.panel,
        border: `1px solid ${c.border}`,
        borderRadius: c.radiusSurface,
        padding: "16px 18px 18px",
        minWidth: 0,
        ...(columns ? { display: "flex", gap: "22px 40px", flexWrap: "wrap", alignItems: "flex-start" } : {}),
        ...style,
      }}
    >
      {children}
    </div>
  );
}

export function SheetColumn({ children, style }: { children: ReactNode; style?: CSSProperties }) {
  return <div style={{ flex: "1 1 420px", minWidth: 0, display: "flex", flexDirection: "column", gap: 22, ...style }}>{children}</div>;
}

export interface Fact {
  label: string;
  /** null, "" or undefined: nothing is set. */
  value: ReactNode;
  mono?: boolean;
  title?: string;
  /** Takes the row: a sentence, or a list. */
  wide?: boolean;
}

const unsetFact = (f: Fact) => f.value == null || f.value === "" || f.value === false;

/** Facts side by side, and one quiet line naming those with nothing set. */
export function Facts({ items, none = "Not set" }: { items: Fact[]; none?: string }) {
  const set = items.filter((f) => !unsetFact(f));
  const missing = items.filter(unsetFact).map((f) => f.label);
  return (
    <div>
      {set.length > 0 && (
        <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fill, minmax(170px, 1fr))", gap: "14px 24px" }}>
          {set.map((f) => (
            <div key={f.label} style={f.wide ? { gridColumn: "1 / -1" } : { minWidth: 0 }}>
              <Field label={f.label} value={f.value} mono={f.mono} title={f.title} />
            </div>
          ))}
        </div>
      )}
      {missing.length > 0 && (
        <div style={{ fontSize: c.fontXs, color: c.textMuted, marginTop: set.length > 0 ? 10 : 0 }}>
          {none}: {missing.join(", ")}
        </div>
      )}
    </div>
  );
}

/** A thing's tags: the same section on every panel, compact while there are none. */
export function TagsSection({
  collapseId,
  tags,
  onChange,
  disabled,
  title,
  error,
  info = "Tags are labels kept in Cronomicon only: never written to Git, and kept across syncs. Nothing runs, or is refused, because of a tag.",
}: {
  collapseId: string;
  tags: string[];
  onChange: (next: string[]) => void;
  disabled?: boolean;
  /** Why they cannot be changed, on hover. */
  title?: string;
  error?: string | null;
  info?: ReactNode;
}) {
  return (
    <Section
      title={`Tags${tags.length ? ` (${tags.length})` : ""}`}
      collapseId={collapseId}
      info={info}
      unset={tags.length === 0 && "None"}
      mark={error ? "⚠ not saved" : undefined}
    >
      <div title={title}>
        <TagEditor tags={tags} onChange={onChange} disabled={disabled} />
      </div>
      {error && <div style={{ fontSize: c.fontXs, color: c.danger, marginTop: 6 }}>{error}</div>}
    </Section>
  );
}

/** The strip: cells side by side, then full-width rows. */
export function StatusStrip({ children, label }: { children: ReactNode; label?: string }) {
  // The cells sit on the border colour with a 1px gap, so the lines between
  // them hold however they wrap.
  return (
    <div
      role={label ? "group" : undefined}
      aria-label={label}
      style={{ display: "flex", flexWrap: "wrap", gap: 1, background: c.border, border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, overflow: "hidden" }}
    >
      {children}
    </div>
  );
}

/** One cell. `tone` tints it: for the one cell that says the state. */
export function StripCell({ children, flex = "1 1 190px", tone }: { children: ReactNode; flex?: string; tone?: string }) {
  return (
    // `12`: the strongest tint on which every status ink still reads at 4.5:1 in both themes.
    <div style={{ flex, minWidth: 0, padding: "14px 18px", background: tone ? `linear-gradient(${tone}12, ${tone}12), ${c.panel}` : c.panel }}>{children}</div>
  );
}

/** The state, in words and in its colour, with what explains it under it. */
export function StripState({ tone, title, children }: { tone: string; title: ReactNode; children?: ReactNode }) {
  return (
    <StripCell flex="1.1 1 240px" tone={tone}>
      <div style={{ fontSize: c.fontHead, fontWeight: 600, color: tone }}>{title}</div>
      {children && <div style={{ color: c.text, marginTop: 3 }}>{children}</div>}
    </StripCell>
  );
}

/** A named fact: small name, large value, a quiet line under it. */
export function StripFact({ label, value, children, flex }: { label: ReactNode; value: ReactNode; children?: ReactNode; flex?: string }) {
  return (
    <StripCell flex={flex}>
      <div style={{ color: c.textSec }}>{label}</div>
      <div style={{ fontSize: c.fontHead, fontWeight: 600, color: c.text, marginTop: 2, overflowWrap: "anywhere" }}>{value}</div>
      {children && <div style={{ color: c.textSec, marginTop: 3 }}>{children}</div>}
    </StripCell>
  );
}

/** A full-width line under the cells: notes, or what is out of the ordinary. */
export function StripRow({ children }: { children: ReactNode }) {
  return <div style={{ flex: "1 0 100%", minWidth: 0, background: c.panel, padding: "10px 18px" }}>{children}</div>;
}

function lastRunWords(status?: string | null): string {
  switch (status) {
    case "success":
      return "Last run succeeded";
    case "danger":
      return "Last run failed";
    case "warning":
      return "Last run ended with a warning";
    case "running":
      return "Running now";
    case "queued":
      return "Waiting to start";
    default:
      return `Last run: ${statusLabel(status)}`;
  }
}

/** How a definition's last run went. A suppressed start is not a run of it (FX-D1): pass it by. */
export function LastRunCell({
  runs,
  loading,
  error,
  neverRan,
  how,
}: {
  /** The newest runs, newest first. */
  runs: (TrendRun & { startedAt?: string | null; queuedAt?: string | null; statusReason?: string | null; statusReasonText?: string })[];
  loading?: boolean;
  error?: string | null;
  neverRan: boolean;
  /** How to make a first run. */
  how: string;
}) {
  const last = runs.find((r) => r.status !== "skipped");
  if (!last) {
    return (
      <StripCell flex="1.1 1 240px">
        {loading ? (
          <InlineLoading what="its runs" />
        ) : error ? (
          <div style={{ color: c.danger }}>Its runs could not be read: {error}</div>
        ) : (
          <>
            <div style={{ fontSize: c.fontHead, fontWeight: 600, color: c.text }}>{neverRan ? "Has not run yet" : "No recent run"}</div>
            {neverRan && <div style={{ color: c.textSec, marginTop: 3 }}>{how}</div>}
          </>
        )}
      </StripCell>
    );
  }
  const active = last.status === "running" || last.status === "queued";
  return (
    <StripState tone={statusTone(last.status).color} title={lastRunWords(last.status)}>
      {last.status === "running" && "since "}
      <When iso={last.startedAt ?? last.queuedAt} />
      {!active && last.durationMs != null && <>, took {fmtDuration(last.durationMs)}</>}
      {last.status !== "queued" && last.statusReason && (
        <div style={{ color: c.textSec, marginTop: 3 }}>
          <Reason stored={last.statusReason} text={last.statusReasonText} />
        </div>
      )}
    </StripState>
  );
}

/** When it runs next: nothing while it is paused. */
export function NextRunCell({ paused, at, children }: { paused: boolean; at?: string | null; children?: ReactNode }) {
  return (
    <StripFact label="Next run" value={paused ? statusLabel("paused") : at ? <When iso={at} /> : "None scheduled"}>
      {children}
    </StripFact>
  );
}

const FORM_KEY = "am_job_trend";
const FORMS: { form: TrendForm; label: string; icon: ReactNode }[] = [
  { form: "bars", label: "Show as bars", icon: <path d="M3 13V8M8 13V3M13 13V6" /> },
  { form: "line", label: "Show as a line", icon: <path d="M1.5 11 5 6.5l3 3 6.5-7" /> },
];

/** The last finished runs, as bars or a line: one choice in this browser for every panel. Nothing until one has finished. */
export function TrendCell({ runs }: { runs: TrendRun[] }) {
  const [form, setForm] = useState<TrendForm>(() => (readChoice(FORM_KEY) === "line" ? "line" : "bars"));
  const choose = (f: TrendForm) => {
    setForm(f);
    writeChoice(FORM_KEY, f);
  };
  const done = finishedRuns(runs);
  if (done.length === 0) return null;
  // A run closed before it began has no duration: counted, but not drawn or averaged.
  const pts = done.filter((r) => r.durationMs != null).reverse();
  const good = done.filter((r) => r.status === "success").length;
  const avg = pts.length > 0 ? Math.round(pts.reduce((a, r) => a + (r.durationMs as number), 0) / pts.length) : null;
  return (
    <StripCell flex="1.6 1 380px">
      <div style={{ display: "flex", alignItems: "flex-start", gap: 12 }}>
        <div style={{ flex: "0 1 auto", minWidth: 0 }}>
          {pts.length > 0 && <DurationChart
            pts={pts}
            form={form}
            width={320}
            tip="below"
            label={`How long ${pts.length < done.length ? `${pts.length} of ` : ""}the last ${done.length} ${byCount(done.length, "run", "runs")} took, oldest first; ${good} succeeded`}
          />}
        </div>
        <div role="group" aria-label="Chart" style={{ display: "flex", gap: 4, marginLeft: "auto" }}>
          {FORMS.map((f) => (
            <button
              key={f.form}
              type="button"
              onClick={() => choose(f.form)}
              aria-pressed={form === f.form}
              aria-label={f.label}
              title={f.label}
              style={{
                display: "inline-flex",
                padding: 6,
                cursor: "pointer",
                borderRadius: c.radiusChip,
                border: `1px solid ${form === f.form ? c.primary : c.border}`,
                background: form === f.form ? `${c.primary}1a` : "transparent",
                color: form === f.form ? c.primary : c.textSec,
              }}
            >
              <svg aria-hidden width={14} height={14} viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
                {f.icon}
              </svg>
            </button>
          ))}
        </div>
      </div>
      <div style={{ color: c.textSec, marginTop: 6 }}>
        <strong style={{ color: c.text }}>
          {good} of the last {done.length}
        </strong>{" "}
        succeeded{avg != null && <>, {fmtDuration(avg)} on average</>}
      </div>
    </StripCell>
  );
}
