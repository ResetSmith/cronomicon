import { useState, type CSSProperties, type ReactNode } from "react";
import { c } from "../../theme";
import type { components } from "../../api/schema";
import { InlineLoading, When, statusLabel, statusTone } from "../../components/ui";
import { DurationChart, trendPoints, type TrendForm } from "../../components/RecentRuns";
import { Reason } from "../../components/Reason";
import { fmtDuration } from "../../utils/datetime";
import { readChoice, writeChoice } from "../../utils/storage";
import { byCount } from "../../utils/words";

// 2.7.2 — the top of a job's panel: is it healthy, how has it been doing, when
// does it run next. The first cell wears the last run's colour; everything
// under the strip is the job's setup and stays quiet.

type Job = components["schemas"]["Job"];
type Run = components["schemas"]["Run"];

const FORM_KEY = "am_job_trend";
const FORMS: { form: TrendForm; label: string; icon: ReactNode }[] = [
  { form: "bars", label: "Show as bars", icon: <path d="M3 13V8M8 13V3M13 13V6" /> },
  { form: "line", label: "Show as a line", icon: <path d="M1.5 11 5 6.5l3 3 6.5-7" /> },
];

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

export function JobStatusStrip({
  job,
  runs,
  loading,
  error,
  neverRan,
  facts,
  children,
}: {
  job: Job;
  /** The newest runs, newest first. */
  runs: Run[];
  loading?: boolean;
  error?: string | null;
  neverRan: boolean;
  /** What is out of the ordinary now (a suppressed fire, a wait), under the three cells. */
  facts?: ReactNode;
  /** The notes' line. */
  children?: ReactNode;
}) {
  const [form, setForm] = useState<TrendForm>(() => (readChoice(FORM_KEY) === "line" ? "line" : "bars"));
  const choose = (f: TrendForm) => {
    setForm(f);
    writeChoice(FORM_KEY, f);
  };
  // A suppressed start is not a run of the job (FX-D1): it is told apart, in facts.
  const last = runs.find((r) => r.status !== "skipped");
  const pts = trendPoints(runs);
  const good = pts.filter((r) => r.status === "success").length;
  const avg = pts.length ? Math.round(pts.reduce((a, r) => a + (r.durationMs as number), 0) / pts.length) : 0;
  const tone = last ? statusTone(last.status).color : c.textSec;
  const active = last?.status === "running" || last?.status === "queued";

  // The cells sit on the border colour with a 1px gap, so the lines between
  // them hold however they wrap.
  const cell = (flex: string): CSSProperties => ({ flex, minWidth: 0, background: c.panel, padding: "14px 18px" });
  const row: CSSProperties = { flex: "1 0 100%", minWidth: 0, background: c.panel, padding: "10px 18px" };

  return (
    <div style={{ display: "flex", flexWrap: "wrap", gap: 1, background: c.border, border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, overflow: "hidden" }}>
      {/* `12`: the strongest tint on which every status ink still reads at 4.5:1 in both themes. */}
      <div style={{ ...cell("1.1 1 240px"), background: last ? `linear-gradient(${tone}12, ${tone}12), ${c.panel}` : c.panel }}>
        {last ? (
          <>
            <div style={{ fontSize: c.fontHead, fontWeight: 600, color: tone }}>{lastRunWords(last.status)}</div>
            <div style={{ color: c.text, marginTop: 3 }}>
              {last.status === "running" && "since "}
              <When iso={last.startedAt ?? last.queuedAt} />
              {!active && last.durationMs != null && <>, took {fmtDuration(last.durationMs)}</>}
            </div>
            {last.status !== "queued" && last.statusReason && (
              <div style={{ color: c.textSec, marginTop: 3 }}>
                <Reason stored={last.statusReason} text={last.statusReasonText} />
              </div>
            )}
          </>
        ) : loading ? (
          <InlineLoading what="its runs" />
        ) : error ? (
          <div style={{ color: c.danger }}>Its runs could not be read: {error}</div>
        ) : (
          <>
            <div style={{ fontSize: c.fontHead, fontWeight: 600, color: c.text }}>{neverRan ? "Has not run yet" : "No recent run"}</div>
            {neverRan && <div style={{ color: c.textSec, marginTop: 3 }}>Run it to start recording history.</div>}
          </>
        )}
      </div>

      {pts.length > 0 && (
        <div style={cell("1.6 1 380px")}>
          <div style={{ display: "flex", alignItems: "flex-start", gap: 12 }}>
            <div style={{ flex: "0 1 auto", minWidth: 0 }}>
              <DurationChart
                pts={pts}
                form={form}
                width={320}
                tip="below"
                label={`How long the last ${pts.length} ${byCount(pts.length, "run", "runs")} took, oldest first; ${good} succeeded`}
              />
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
                    padding: 5,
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
              {good} of the last {pts.length}
            </strong>{" "}
            succeeded, {fmtDuration(avg)} on average
          </div>
        </div>
      )}

      <div style={cell("1 1 190px")}>
        <div style={{ color: c.textSec }}>Next run</div>
        <div style={{ fontSize: c.fontHead, fontWeight: 600, color: c.text, marginTop: 2 }}>
          {job.status === "paused" ? statusLabel("paused") : job.nextRunAt ? <When iso={job.nextRunAt} /> : "None scheduled"}
        </div>
        {job.pendingRunAt && (
          <div style={{ color: c.textSec, marginTop: 3 }}>
            Scheduled ad-hoc run: <When iso={job.pendingRunAt} />
          </div>
        )}
      </div>

      {facts && <div style={row}>{facts}</div>}
      {children && <div style={row}>{children}</div>}
    </div>
  );
}
