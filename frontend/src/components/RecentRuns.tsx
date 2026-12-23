import { Fragment, useEffect, useRef, useState } from "react";
import { c } from "../theme";
import type { components } from "../api/schema";
import { Badge, DetailCell, HoverTr, InlineLoading, Pager, SectionLabel, When, statusLabel, statusTone, type PagerState } from "./ui";
import { RunnerCell, TraceId } from "../views/history/shared";
import { RunLog } from "../views/history/RunLog";
import { fmtDuration } from "../utils/datetime";
import { TRIGGERED_BY, runTrigger } from "./runVocabulary";
import { Reason } from "./Reason";

// Shared run-history UI extracted from Jobs.tsx (v0.47.21) so the Runners view
// can reuse it for per-runner job history. Both callers fetch GET /runs with
// their own filter (job=… vs runnerId=…) and pass the resulting runs in; this
// module is purely presentational.

type Run = components["schemas"]["Run"];

const RECENT_RUNS_MAX_H = 340;

// 2.7.0 — a list with a Job column (a runner's) in a narrow column: Trace,
// Result, Started and Duration are fixed at 462px and By at 104, so under
// about 650px the Job column, which takes what is left, had nothing left and
// vanished. By gives way first: below this width it is not drawn, and who
// started the run is the Job cell's tooltip. Unknown width (no measurement
// yet, or no ResizeObserver) keeps By, as before. (2.7.2: Started is a date
// and time now, up to "Dec 31, 2026, 12:22 PM", so 170px, not 118.)
const BY_MIN_W = 652;
export function showsBy(showJob: boolean, width: number | null): boolean {
  return !showJob || width == null || width >= BY_MIN_W;
}


// A function, not a module-level const, so a theme toggle re-reads the active
// palette (theme.ts: never capture token values in module-level constants).
// `sticky` is false once a row is expanded (FX-11): with the container's own
// scrollport gone, a sticky header would pin against the PAGE scroll and paint
// over the log the operator just opened.
const runTh = (sticky: boolean): React.CSSProperties => ({ textAlign: "left", padding: "7px 12px", fontSize: c.fontXs, fontFamily: c.sansCond, fontWeight: 600, color: c.textMuted, textTransform: "uppercase", letterSpacing: 0.7, whiteSpace: "nowrap", ...(sticky ? { position: "sticky" as const, top: 0, zIndex: 1 } : null), background: c.panel2 });
const runTdBase: React.CSSProperties = { padding: "7px 12px", whiteSpace: "nowrap" };

// 2.7.2 (F5): the badge's tone (statusTone), so a successful run's dot is the
// green of its badge, not the primary blue.
function runDotColor(status?: Run["status"]): string {
  return statusTone(status).color;
}

/** The finished runs a trend draws, oldest first: the newest 20 with a duration. */
export function trendPoints(runs: Run[]): Run[] {
  return runs
    .filter((r) => r.durationMs != null && r.status !== "running" && r.status !== "queued" && r.status !== "skipped")
    .slice(0, 20)
    .reverse();
}

export type TrendForm = "bars" | "line";

// Recent run durations, oldest to newest, as a spark line or as bars (the job
// panel's strip offers both). Each run wears its result's colour, so a failing
// tail is visible at a glance. Pure SVG, no deps. The two forms share a size,
// so changing one for the other moves nothing around it.
export function DurationChart({ pts, form = "line", width: W = 280, label, tip = "above" }: { pts: Run[]; form?: TrendForm; width?: number; label?: string; /** Where a run's hover label goes: below, in a box that clips its top edge. */ tip?: "above" | "below" }) {
  const [hover, setHover] = useState<number | null>(null);
  const vals = pts.map((r) => r.durationMs as number);
  const max = Math.max(...vals);
  const min = Math.min(...vals);
  const span = max - min || 1;
  const H = 46, pad = 5;
  const step = Math.min(18, W / Math.max(1, vals.length));
  const at = vals.map((v, i) => {
    if (form === "bars") {
      // From zero, so a bar twice as tall took twice as long; never too short to see.
      const h = Math.max(4, max > 0 ? (v / max) * (H - 2) : 4);
      return { x: i * step + step / 2, y: H - h, h };
    }
    return { x: vals.length > 1 ? pad + (i / (vals.length - 1)) * (W - pad * 2) : W / 2, y: pad + (1 - (v - min) / span) * (H - pad * 2), h: 0 };
  });
  const on = (i: number) => ({
    onMouseEnter: () => setHover(i),
    onMouseLeave: () => setHover((h) => (h === i ? null : h)),
  });
  return (
    <div style={{ position: "relative", flexShrink: 0, width: W, maxWidth: "100%" }}>
      <svg width={W} height={H} viewBox={`0 0 ${W} ${H}`} role={label ? "img" : undefined} aria-label={label} data-form={form} style={{ display: "block", maxWidth: "100%" }}>
        {form === "line" && (
          <polyline points={at.map((p) => `${p.x},${p.y}`).join(" ")} fill="none" stroke={c.primary} strokeWidth="1.5" strokeLinejoin="round" strokeLinecap="round" />
        )}
        {at.map((p, i) =>
          form === "bars" ? (
            <g key={i}>
              {/* A run that went well is the quiet one. */}
              <rect x={p.x - step / 2} y={p.y} width={step - 4} height={p.h} rx={2} fill={runDotColor(pts[i].status)} opacity={pts[i].status === "success" ? 0.75 : 1} style={{ pointerEvents: "none" }} />
              <rect x={p.x - step / 2} y={0} width={step} height={H} fill="transparent" style={{ cursor: "pointer" }} {...on(i)} />
            </g>
          ) : (
            <g key={i}>
              {/* The visible dot is non-interactive so the larger transparent hit
                  circle layered on top catches the hover across its whole area. */}
              <circle cx={p.x} cy={p.y} r={2.5} fill={runDotColor(pts[i].status)} style={{ pointerEvents: "none" }} />
              <circle cx={p.x} cy={p.y} r={8} fill="transparent" style={{ cursor: "pointer" }} {...on(i)} />
            </g>
          ),
        )}
      </svg>
      {hover != null && at[hover] && (
        <div
          style={{
            position: "absolute",
            left: Math.min(Math.max(at[hover].x, 50), W - 50),
            top: tip === "below" ? H + 4 : at[hover].y - 8,
            transform: tip === "below" ? "translate(-50%, 0)" : "translate(-50%, -100%)",
            padding: "3px 7px",
            background: c.panel,
            border: `1px solid ${c.border}`,
            borderRadius: c.radiusChip,
            fontSize: c.fontXs,
            fontWeight: 600,
            color: c.text,
            whiteSpace: "nowrap",
            pointerEvents: "none",
            boxShadow: "0 2px 10px rgba(0,0,0,0.35)",
            zIndex: 5,
          }}
        >
          {statusLabel(pts[hover].status)}, {fmtDuration(pts[hover].durationMs)}
        </div>
      )}
    </div>
  );
}

// The captioned spark line on a runner's panel.
export function DurationTrend({ runs }: { runs: Run[] }) {
  const pts = trendPoints(runs);
  if (pts.length < 2) return null;
  const avg = Math.round(pts.reduce((a, r) => a + (r.durationMs as number), 0) / pts.length);
  return (
    // EV-2/R7 — frameless. This was a tinted, bordered card sitting beside a bare
    // table in the same column, so two lists of equal standing were contained
    // differently for no reason. The column split does the grouping now.
    <div style={{ display: "flex", alignItems: "center", gap: 18 }}>
      <div>
        <SectionLabel>Duration trend</SectionLabel>
        <div style={{ fontSize: c.fontSm, color: c.textSec }}>
          Last {pts.length} runs · avg <strong style={{ color: c.text }}>{fmtDuration(avg)}</strong>
        </div>
      </div>
      <DurationChart pts={pts} />
    </div>
  );
}

// Recent runs table, each row expandable to its redacted log (same drill-in
// pattern as the History › Executions tab). `label` / `emptyText` let each caller
// EV-1 — the CALLER supplies the section caption (wrap this in a `Section`).
// It used to own an optional `label`, which left Runners passing `label=""` to
// suppress a caption it had already rendered from outside while Jobs relied on
// the default — two conventions for one component. Only `emptyText` stays
// per-caller, because the empty state is genuinely view-specific.
export function RecentRuns({
  runs,
  loading,
  error,
  emptyText = "No runs recorded yet.",
  pager,
  page = 0,
  total = 0,
  noun = "runs",
  showJob = false,
  showRunner = false,
  fill = false,
  sizes,
}: {
  runs: Run[];
  loading: boolean;
  error: string | null;
  emptyText?: string;
  /** Optional server-side paging (PP-H7 pattern): when the caller owns a
   * usePager() and fetches per page, pass it (plus page/total) and the table
   * grows a Pager footer. The footer sits INSIDE the border but OUTSIDE the
   * scrollport, so it stays put while the rows scroll. Rendered only once the
   * history outgrows a single page — an expanded row with three runs should not
   * carry a full pager strip. */
  pager?: PagerState;
  page?: number;
  total?: number;
  noun?: string;
  /** Adds a Job column: for a list that spans jobs (a runner's), not one job's own runs. */
  showJob?: boolean;
  /** Adds a Runner column (2.7.0): for a list given the panel's full width, a job's own runs. Not with showJob. */
  showRunner?: boolean;
  /**
   * Fill the height the parent gives (a flex column), instead of the fixed
   * ~10-row cap: the box runs to the bottom of its column, the rows scroll
   * inside it when they do not fit, and the footer stays at the bottom. The
   * loading, error and empty states sit in the same box, so the space is the
   * list's whether or not it has rows. An expanded log still grows the box
   * (FX-11). Never shorter than the fixed cap.
   */
  fill?: boolean;
  /** The page sizes the footer offers (Pager's own default when omitted); one size means no chooser. */
  sizes?: number[];
}) {
  const [openTrace, setOpenTrace] = useState<string | null>(null);
  const outer = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState<number | null>(null);
  useEffect(() => {
    const el = outer.current;
    if (!showJob || !el || typeof ResizeObserver === "undefined") return;
    const measure = () => setWidth(el.clientWidth || null);
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [showJob]);
  const withBy = showsBy(showJob, width);
  // Keyed off a row that is actually present, not merely off a remembered trace
  // id: a refetch that drops the expanded run must restore the cap with it.
  const expanded = runs.some((r) => r.traceId === openTrace);
  // A filling list always carries its footer once it has rows: it anchors the
  // bottom of the box and says how many there are.
  const showPager = !!pager && (total > pager.pageSize || page > 0 || (fill && runs.length > 0));
  // With a Job column the exit code rides beside the result (shown when it is
  // not zero) instead of holding a column, and the widths are fixed: Trace,
  // Result, Started and Duration take what they need, Job and By share the
  // rest and shorten with an ellipsis, so the table never scrolls sideways.
  const withRunner = showRunner && !showJob;
  const colCount = (withRunner ? 7 : 6) - (withBy ? 0 : 1);
  const clip: React.CSSProperties = { overflow: "hidden", textOverflow: "ellipsis" };
  const runTd: React.CSSProperties = showJob ? { ...runTdBase, padding: "7px 8px 7px 12px" } : runTdBase;
  const box: React.CSSProperties = { border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, overflow: "hidden" };
  // Filling: the box is a flex column as tall as its parent allows.
  const fillBox: React.CSSProperties = { ...box, flex: 1, display: "flex", flexDirection: "column", minHeight: RECENT_RUNS_MAX_H };
  const blocked = (node: React.ReactNode) => (
    <div style={{ ...fillBox, alignItems: "center", justifyContent: "center", padding: 16, textAlign: "center" }}>{node}</div>
  );
  return (
    <div ref={outer} style={fill ? { flex: 1, display: "flex", flexDirection: "column", minHeight: 0 } : undefined}>
      {loading ? (
        fill ? blocked(<InlineLoading what="runs" />) : <InlineLoading what="runs" />
      ) : error ? (
        fill ? blocked(<span style={{ fontSize: c.fontSm, color: c.danger }}>{error}</span>) : <div style={{ fontSize: c.fontSm, color: c.danger, padding: "8px 0" }}>{error}</div>
      ) : runs.length === 0 ? (
        fill ? blocked(<span style={{ fontSize: c.fontSm, color: c.textMuted }}>{emptyText}</span>) : <div style={{ fontSize: c.fontSm, color: c.textMuted, padding: "8px 0" }}>{emptyText}</div>
      ) : (
        // Cap the list at ~10 rows tall and scroll the rest. The header is sticky
        // so the columns stay labelled while scrolling.
        //
        // FX-11 — the cap applies to the COLLAPSED list only. RunLog's <pre> is
        // 400px tall, so an expanded drill-in inside a 340px scrollport produced
        // nested scrollbars, shoved the clicked row out of view by its own
        // expansion, and let the sticky <th> paint over the top of the log. A log
        // you deliberately expanded is the thing you came to read, so the container
        // grows to it instead.
        //
        // Filling (`fill`): the scrollport takes what is left of the box and the
        // table sits in it absolutely, so the rows never set the box's height:
        // the parent's column does, and rows past it scroll.
        <div style={fill ? fillBox : box}>
        {((table: React.ReactNode) =>
          fill && !expanded ? (
            <div style={{ flex: "1 1 0", minHeight: 0, position: "relative" }}>
              <div style={{ position: "absolute", inset: 0, overflow: "auto" }}>{table}</div>
            </div>
          ) : (
            <div style={{ maxHeight: expanded || fill ? undefined : RECENT_RUNS_MAX_H, overflowY: expanded ? "visible" : "auto", overflowX: "auto" }}>{table}</div>
          ))(
          <table style={{ width: "100%", borderCollapse: "collapse", fontSize: c.fontSm, tableLayout: showJob ? "fixed" : "auto" }}>
            {showJob && (
              <colgroup>
                <col style={{ width: 138 }} />
                <col />
                <col style={{ width: 170 }} />
                <col style={{ width: 74 }} />
                <col style={{ width: 80 }} />
                {withBy && <col style={{ width: 116 }} />}
              </colgroup>
            )}
            <thead>
              <tr style={{ background: c.panel2 }}>
                <th style={runTh(!expanded)}>Trace</th>
                {showJob && <th style={runTh(!expanded)}>Job</th>}
                <th style={runTh(!expanded)}>Result</th>
                <th style={runTh(!expanded)}>Started</th>
                <th style={runTh(!expanded)}>Duration</th>
                {!showJob && <th style={runTh(!expanded)}>Exit</th>}
                {withRunner && <th style={runTh(!expanded)}>Runner</th>}
                {withBy && <th style={runTh(!expanded)}>{TRIGGERED_BY}</th>}
              </tr>
            </thead>
            <tbody>
              {runs.map((r) => {
                const open = openTrace === r.traceId;
                return (
                  <Fragment key={r.traceId}>
                    <HoverTr
                      onClick={() => setOpenTrace(open ? null : (r.traceId ?? null))}
                      tint={open ? c.primaryBg : undefined}
                      hoverTint={open ? c.primaryBg : c.panelHover}
                    >
                      <td style={runTd}><TraceId id={r.traceId} color={c.accent} /></td>
                      {showJob && (
                        <td style={{ ...runTd, ...clip }} title={withBy ? (r.jobName ?? undefined) : `${r.jobName ?? "—"} · ${runTrigger({ kind: r.triggerKind, by: r.triggeredBy, schedule: r.scheduleName, setup: r.setupAction, workflow: r.workflowName })}`}>
                          {r.jobName ?? "—"}
                          {r.jobNameNow && <span style={{ color: c.textSec }}> (now {r.jobNameNow})</span>}
                        </td>
                      )}
                      <td style={runTd}>
                        {r.status ? <Badge status={r.status} label={statusLabel(r.status)} /> : "—"}
                        {showJob && !!r.exitCode && (
                          <span title={`Exit code ${r.exitCode}`} style={{ marginLeft: 6, fontFamily: c.mono, fontSize: c.fontXs, color: c.danger }}>
                            {r.exitCode}
                          </span>
                        )}
                      </td>
                      {/* 2.7.2 (item 2): the date and time, the relative words in the title. */}
                      <td style={{ ...runTd, color: c.textSec }}><When iso={r.startedAt} /></td>
                      <td style={{ ...runTd, fontFamily: c.mono }}>{r.durationMs != null ? fmtDuration(r.durationMs) : "—"}</td>
                      {!showJob && <td style={{ ...runTd, fontFamily: c.mono, color: r.exitCode ? c.danger : c.textSec }}>{r.exitCode ?? "—"}</td>}
                      {withRunner && (
                        <td style={{ ...runTd, maxWidth: 240 }}>
                          <RunnerCell executor={r.executor} runnerName={r.runnerName} />
                        </td>
                      )}
                      {withBy && (
                        <td style={{ ...runTd, color: c.textSec, ...(showJob ? clip : null) }} title={showJob ? runTrigger({ kind: r.triggerKind, by: r.triggeredBy, schedule: r.scheduleName, setup: r.setupAction, workflow: r.workflowName }) : undefined}>
                          {runTrigger({ kind: r.triggerKind, by: r.triggeredBy, schedule: r.scheduleName, setup: r.setupAction, workflow: r.workflowName })}
                        </td>
                      )}
                    </HoverTr>
                    {open && r.traceId && (
                      <tr>
                        <DetailCell colSpan={colCount} padding="10px 14px" background={c.panel} cellStyle={{ borderBottom: `1px solid ${c.border}` }}>
                          {/* width:0 + minWidth:100% collapses this cell's intrinsic
                              width so an unbreakable log line (a long path, a URL, a
                              base64 blob) can never inflate the table and drag the
                              run columns wide with it — the overflow scrolls inside
                              RunLog's own <pre> (overflowX:auto), which is the view
                              the operator is actually reading. */}
                          <div style={{ width: 0, minWidth: "100%" }}>
                            {r.statusReason && (
                              <div style={{ fontSize: c.fontXs, color: c.warning, marginBottom: 8 }}>Reason: <Reason stored={r.statusReason} text={r.statusReasonText} /></div>
                            )}
                            {/* EP-8b — this is the drill-in an operator opens right
                                after pressing Run, so it is the surface tailing
                                matters most on. */}
                            <RunLog traceId={r.traceId} label="" height={fill ? "column" : "wide"} active={r.status === "running" || r.status === "queued"} />
                          </div>
                        </DetailCell>
                      </tr>
                    )}
                  </Fragment>
                );
              })}
            </tbody>
          </table>
        )}
        {showPager && <Pager pager={pager!} page={page} total={total} noun={noun} shown={runs.length} sizes={sizes} />}
        </div>
      )}
    </div>
  );
}
