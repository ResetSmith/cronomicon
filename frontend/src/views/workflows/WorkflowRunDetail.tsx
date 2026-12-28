import { Suspense, lazy, useMemo, useRef, useState } from "react";
import { api } from "../../api/client";
import { useGet } from "../../hooks";
import { c } from "../../theme";
import { Btn, BtnLink, CopyText, Section, SectionLabel, When, statusLabel, statusTone } from "../../components/ui";
import { PanelBar, PanelStack, Sheet, SheetColumn, StatusStrip, StripFact, StripRow, StripState } from "../../components/panelParts";
import { KindTag } from "../../components/receivesParts";
import { badgeStyle, fmtDuration, type WfRunStep, type WfStep } from "./shared";
import { StepChain } from "./StepChain";
import { normalizeGraph } from "./graphView";
import { RunLog } from "../history/RunLog";
import { RunContact, StoppedBadge, WorkflowRunLink, definitionHref, shortTrace } from "../history/shared";
import { RunNotesPanel } from "../history/RunNotes";
import { fmtStamp } from "../../utils/datetime";
import { Reason } from "../../components/Reason";
import { TRIGGERED_BY, actorLabel, isFailed } from "../../components/runVocabulary";

// WC-R1: the dagre canvas loads on demand (xyflow + dagre share the editor's chunk).
const WorkflowCanvasLazy = lazy(() => import("./WorkflowCanvas").then((m) => ({ default: m.WorkflowCanvas })));

interface RunDetailResp {
  status?: string;
  workflowName?: string;
  queuedAt?: string | null;
  startedAt?: string | null;
  durationMs?: number | null;
  /** 2.7.2: why it was suppressed, or which step never started and why. */
  statusReason?: string | null;
  statusReasonText?: string;
  /** 2.7.3: the step at which a person stopped it, on a failed run with no reason of its own. */
  stoppedStep?: StoppedStep;
  /** 2.7.3: the run whose step this one was. */
  parentWorkflowName?: string;
  parentTraceId?: string;
  steps?: WfRunStep[];
  graph?: WfStep[];
  workflowUid?: string | null;
  /** Whose run it is (2.5.2 OP4), for the notes' author labels. */
  ownerAgency?: string;
  /** 2.5.2 OP-2 — who to call: the workflow's annotation. */
  annotation?: { contact: string; critical: boolean; agencyContact?: string };
}

interface StoppedStep {
  kind: "job" | "workflow";
  name: string;
  by?: string;
  started: boolean;
  inWorkflow?: string;
}

/** "load was stopped by ops@example.com before it started". */
function stoppedWords(s: StoppedStep): string {
  const what = s.inWorkflow ? `${s.name}, a step of ${s.inWorkflow},` : s.name;
  if (s.kind === "workflow") return `${what} was cancelled`;
  return `${what} was stopped${s.by ? ` by ${actorLabel(s.by)}` : ""}${s.started ? "" : " before it started"}`;
}

// Shared workflow-run drill-down (WB-O1/O3/O4/O5): a grouped step-graph view
// (StepChain over the per-run snapshot with live status, WB-O3) plus a flat
// execution timeline where each non-system step expands to its redacted resolved
// context and job-run log (WB-O1/O4 — step.id IS the child-run trace id). Consumed
// by both the Workflows page (the expanded row's compact runs table) and History
// (WorkflowRunsTab) so the two surfaces never drift.
export function WorkflowRunDetail({ traceId, live, showOwner = true }: { traceId: string; live?: boolean; showOwner?: boolean }) {
  // While the run is in flight, poll so step status/duration advance live; stop
  // once terminal (WB-O2).
  const { data: read, error, loading } = useGet<RunDetailResp>(
    () => api.GET("/workflow-runs/{traceId}", { params: { path: { traceId } } }),
    [traceId],
    live ? 4000 : undefined,
  );
  // What was last read of THIS run. The read when a run ends is a first load to
  // useGet, which clears the data if it fails; the notes below hold a draft.
  const kept = useRef<{ traceId: string; data: RunDetailResp } | null>(null);
  if (read && !loading) kept.current = { traceId, data: read };
  const data = read ?? (kept.current?.traceId === traceId ? kept.current.data : null);
  const steps = data?.steps ?? [];
  const graph = data?.graph ?? [];
  // WC-R1: chain-vs-canvas per the same rule the Workflows page uses, plus the
  // per-node status map so the canvas tints each job by its child run's outcome.
  const g = useMemo(() => normalizeGraph(graph), [graph]);

  // Only with nothing read yet: a read that fails later is said beside what was
  // read before it.
  if (loading && !data) return <div style={muted()}>Loading steps…</div>;
  if (error && !data) {
    const why = <div style={{ ...muted(), color: c.danger }}>Error loading run: {error}</div>;
    // On a sheet of its own, unless it stands on the workflow's already: danger
    // ink is under 4.5:1 on the row's dark tint.
    return showOwner ? <Sheet>{why}</Sheet> : why;
  }
  const stale = error ? (
    <div role="alert" style={{ color: c.danger, overflowWrap: "anywhere" }}>
      Could not read this run again: {error}. What is below was read before.
    </div>
  ) : null;
  // 2.5.2 OP4 — the run's acknowledgement and notes, beside who to call.
  const notes = (
    <RunNotesPanel
      kind="workflow"
      traceId={traceId}
      agencyId={data?.ownerAgency}
      offerAck={isFailed(data?.status) || data?.status === "running"}
    />
  );
  const running = data?.status === "running" || data?.status === "queued";
  // WB-O3: a still-starting run reads differently from one that recorded none.
  const noSteps = steps.length === 0 && graph.length === 0 && <div style={muted()}>{running ? "Steps are starting…" : "No step-level detail recorded for this run."}</div>;
  const outcomes = stepOutcomes(steps, graph);
  // With no job run too: a workflow may run sub-workflows only.
  const stepGraph = graph.length > 0 && (
    <Section title="Step graph" collapseId="workflowrun.graph">
      {g.useCanvas ? (
        <Suspense fallback={<div style={muted()}>Loading graph…</div>}>
          <WorkflowCanvasLazy steps={g.def} statusById={g.statusById} height={380} />
        </Suspense>
      ) : (
        <div style={{ overflowX: "auto", paddingBottom: 4 }}>
          <StepChain steps={graph} />
        </div>
      )}
    </Section>
  );
  const timeline = steps.length > 0 && (
    <Section title="Execution timeline" collapseId="workflowrun.timeline">
      <div style={{ display: "flex", flexDirection: "column" }}>
        {steps.map((step, i) => (
          <StepRow key={step.id ?? i} step={step} isLast={i === steps.length - 1} />
        ))}
      </div>
    </Section>
  );
  // 2.7.2: which step never started and why, or why the whole run was
  // suppressed. Null when a step ran and failed: its own log says that. 2.7.3:
  // or which step a person stopped.
  const reason = data?.statusReason || data?.stoppedStep ? (
    <div role="note" style={{ color: c.text, overflowWrap: "anywhere" }}>
      <strong>{isFailed(data.status) ? "Why it failed: " : "Reason: "}</strong>
      {data.statusReason ? <Reason stored={data.statusReason} text={data.statusReasonText} /> : stoppedWords(data.stoppedStep!)}
    </div>
  ) : null;
  // 2.7.3: a sub-workflow's run says whose step it was, and opens that run.
  const parent = data?.parentWorkflowName ? (
    <>
      Workflow step of{" "}
      <WorkflowRunLink run={{ workflowTraceId: data.parentTraceId, workflowName: data.parentWorkflowName, ownerAgency: data.ownerAgency }} />
    </>
  ) : null;

  // On a workflow's own panel this opens inside its Recent runs, which is on a
  // sheet already, under a row that says the result: the parts alone, on no
  // sheet of their own.
  if (!showOwner) {
    return (
      <PanelStack style={{ gap: 18 }}>
        <PanelBar />
        {stale}
        {parent && <div style={{ color: c.textSec }}>{parent}</div>}
        {reason}
        {notes}
        {noSteps}
        {stepGraph}
        {timeline}
      </PanelStack>
    );
  }

  return (
    // 2.7.2: in the job panel's format (panelParts.tsx).
    <PanelStack>
      <PanelBar
        actions={
          // The link opens the workflow in the agency in use, which is the
          // run's: History shows a run in its own agency (2.5.2 OP-2).
          data?.workflowUid && (
            <BtnLink to={definitionHref("workflow", data.workflowUid)}>Open workflow</BtnLink>
          )
        }
      >
        {data?.workflowName && <strong style={{ color: c.text, marginRight: 10 }}>{data.workflowName}</strong>}
        <CopyText text={traceId} />
      </PanelBar>
      {stale && <Sheet>{stale}</Sheet>}
      <StatusStrip>
        <StripState tone={statusTone(data?.status).color} title={statusLabel(data?.status) || "—"}>
          <When iso={data?.startedAt ?? data?.queuedAt} />
          {data?.durationMs != null && <>, took {fmtDuration(data.durationMs)}</>}
        </StripState>
        {/* How it was started is the row's to say: this answer has no
            triggerKind, and the name alone reads a scheduled run as a person's.
            A sub-workflow's run is the one it does say (2.7.3). */}
        {parent && <StripFact label={TRIGGERED_BY} value={parent} />}
        {data?.annotation && (
          <StripFact label="Contact" value={<RunContact contact={data.annotation.contact} critical={data.annotation.critical} agencyContact={data.annotation.agencyContact} />} />
        )}
        <StripFact label="Steps" value={outcomes.length}>
          {stepsWords(outcomes)}
        </StripFact>
        {reason && <StripRow>{reason}</StripRow>}
      </StatusStrip>
      <Sheet columns>
        <SheetColumn>
          {stepGraph}
          {timeline}
          {noSteps}
        </SheetColumn>
        <SheetColumn>{notes}</SheetColumn>
      </Sheet>
    </PanelStack>
  );
}

/** How each step that was reached went, once and as its last attempt left it:
    one that failed and then succeeded has succeeded. A sub-workflow is a step
    with no job run of its own, so only the graph has it. */
function stepOutcomes(steps: WfRunStep[], graph: WfStep[]): (string | null | undefined)[] {
  const subs = (nodes: WfStep[]): WfStep[] =>
    nodes.flatMap((n) => [...(n.type === "workflow" && n.status ? [n] : []), ...[n.jobs, n.steps, n.pass, n.fail].flatMap((inner) => subs(inner ?? []))]);
  return [...steps.filter((s) => s.stepType !== "system" && (s.attempts == null || s.attempt === s.attempts)), ...subs(graph)].map((s) => s.status);
}

/** What of it is out of the ordinary: "1 failed, 2 skipped". */
function stepsWords(outcomes: (string | null | undefined)[]): string {
  const failed = outcomes.filter((s) => isFailed(s)).length;
  const skipped = outcomes.filter((s) => s === "skipped").length;
  return [failed && `${failed} failed`, skipped && `${skipped} skipped`].filter(Boolean).join(", ");
}

function StepRow({ step, isLast }: { step: WfRunStep; isLast: boolean }) {
  const [open, setOpen] = useState(false);
  const isSystem = step.stepType === "system";
  const sColor = statusTone(step.status).color;
  const isSkipped = step.status === "skipped";
  const ctx = step.contextSnapshot ?? null;
  const hasCtx = !!ctx && Object.keys(ctx).length > 0;
  // A skipped step (an untaken arm, or a job already active) never ran, so it has no log to drill into.
  const canDrill = !isSystem && !!step.id && !isSkipped;

  return (
    <div style={{ display: "flex" }}>
      {/* timeline rail */}
      <div style={{ width: 26, display: "flex", flexDirection: "column", alignItems: "center", flexShrink: 0 }}>
        <div
          style={{
            width: isSystem ? 9 : 13,
            height: isSystem ? 9 : 13,
            borderRadius: "50%",
            background: isSkipped ? "transparent" : sColor,
            border: isSkipped ? `2px dashed ${c.textSec}` : `2px solid ${sColor}`,
            flexShrink: 0,
            marginTop: isSystem ? 6 : 4,
          }}
        />
        {!isLast && <div style={{ width: 2, flex: 1, background: c.border, minHeight: 10 }} />}
      </div>

      {/* step content */}
      <div style={{ flex: 1, paddingBottom: isLast ? 0 : 6, minWidth: 0 }}>
        {isSystem ? (
          <div style={{ padding: "4px 10px", borderRadius: c.radiusSurface, background: c.panel2, marginBottom: 4 }}>
            <div style={{ display: "flex", alignItems: "center", gap: 6, fontSize: c.fontSm }}>
              <span style={{ color: c.textSec, fontSize: c.fontXs }}>⚙</span>
              <span style={{ fontWeight: 500, color: c.textSec }}>{step.stepName}</span>
              <span style={{ color: c.textSec, fontSize: c.fontXs, marginLeft: "auto", flexShrink: 0 }}>{fmtDuration(step.durationMs)}</span>
            </div>
            {step.detail && (
              <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 3, paddingLeft: 16, fontFamily: c.mono }}><Reason stored={step.detailCode ?? step.detail} text={step.detail} /></div>
            )}
          </div>
        ) : (
          <div
            style={{
              padding: "8px 12px",
              borderRadius: c.radiusSurface,
              border: `1px solid ${step.status === "danger" ? `${c.danger}50` : c.border}`,
              background: step.status === "danger" ? `${c.danger}10` : c.panel,
              marginBottom: 4,
            }}
          >
            {/* Dimmed here and not on the card: the reason below is to be read. */}
            <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap", opacity: isSkipped ? 0.6 : 1 }}>
              {step.stepType && step.stepType !== "job" && (
                <KindTag title={`${step.stepType} step`}>{step.stepType}</KindTag>
              )}
              {step.jobType && (
                <KindTag>{step.jobType}</KindTag>
              )}
              <span style={{ fontWeight: 600, color: c.text, fontSize: c.fontSm, textDecoration: isSkipped ? "line-through" : "none" }}>
                {step.stepName}
              </span>
              {step.attempts != null && (
                <span style={{ color: c.textSec, fontSize: c.fontXs }}>
                  attempt {step.attempt} of {step.attempts}
                </span>
              )}
              <span style={badgeStyle(sColor)}>{statusLabel(step.status ?? "") || step.status || "—"}</span>
              {step.stoppedBy && <StoppedBadge by={actorLabel(step.stoppedBy)} />}
              {step.id && (
                <code title={step.id} style={{ fontFamily: c.mono, fontSize: c.fontXs, color: c.accent }}>
                  {shortTrace(step.id)}
                </code>
              )}
              <span style={{ marginLeft: "auto", display: "flex", alignItems: "center", gap: 10, flexShrink: 0 }}>
                <span style={{ color: c.textSec, fontSize: c.fontXs, fontFamily: c.mono }}>{fmtDuration(step.durationMs)}</span>
                {(canDrill || hasCtx) && (
                  <Btn small onClick={() => setOpen((o) => !o)} ariaExpanded={open}>
                    {open ? "Hide" : "Details"}
                  </Btn>
                )}
              </span>
            </div>
            {step.detail && <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4, overflowWrap: "anywhere" }}><Reason stored={step.detailCode ?? step.detail} text={step.detail} /></div>}
            {step.stoppedBy && (
              <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4, overflowWrap: "anywhere" }}>
                Stopped by {actorLabel(step.stoppedBy)}
                {!step.startedAt && " before it started"}
              </div>
            )}
            {step.startedAt && (
              <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4 }}>
                {fmtStamp(step.startedAt)} → {step.finishedAt ? fmtStamp(step.finishedAt) : "…"}
              </div>
            )}
            {open && (
              <div style={{ marginTop: 12, display: "flex", flexDirection: "column", gap: 14 }}>
                {hasCtx && <ContextTable ctx={ctx!} />}
                {/* EP-8b — a step's own status decides whether its log tails;
                    an earlier finished step in the same run must not poll. */}
                {canDrill && <RunLog traceId={step.id!} height="wide" active={step.status === "running" || step.status === "queued"} />}
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}

function ContextTable({ ctx }: { ctx: Record<string, string> }) {
  const entries = Object.entries(ctx);
  return (
    <div>
      <SectionLabel>Resolved context (env + outputs; secrets redacted)</SectionLabel>
      <div style={{ border: `1px solid ${c.border}`, borderRadius: c.radiusSurface, overflow: "hidden" }}>
        <table style={{ width: "100%", borderCollapse: "collapse", fontSize: c.fontSm }}>
          <tbody>
            {entries.map(([k, v], i) => (
              <tr key={k} style={{ borderTop: i === 0 ? "none" : `1px solid ${c.border}` }}>
                <td style={{ padding: "5px 10px", fontFamily: c.mono, color: c.textSec, whiteSpace: "nowrap", verticalAlign: "top", width: 1 }}>{k}</td>
                <td style={{ padding: "5px 10px", fontFamily: c.mono, color: c.text, wordBreak: "break-all" }}>{v}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}

// Functions, not module-level consts, so a theme toggle re-reads the active
// palette. Capturing c.* tokens at module load freezes the load-time theme
// (default: dark). See theme.ts: "never capture token values in module-level
// constants."
const muted = (): React.CSSProperties => ({ color: c.textSec, fontSize: c.fontSm, padding: "8px 0" });
