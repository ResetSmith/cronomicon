import { Fragment, useEffect, useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { api } from "../../api/client";
import { useEnsureAgency } from "../../agency";
import { useGet, useLiveGet, paged, useColumnWidths, useTableSort } from "../../hooks";
import { ColumnsMenu, TableHead, renderCells, useTableColumns } from "../../components/table";
import { useNameDisambiguator } from "../../utils/disambiguate";
import { type SortColumn } from "../../utils/sort";
import { c } from "../../theme";
import { RUN_TYPES } from "../../runtypes";
import { EmptyRow, ErrorMsg, Field, FilterSelect, Loading, Pager, SearchInput, StatusBadge, RunnerCell, LostBadge, StoppedBadge, isRunnerLost, filterBar, fmtDuration, mono, RunContact, RunPivotChip, definitionHref, TraceId, td, th, usePager } from "./shared";
import { Btn, BtnLink, CappedList, CopyText, fieldLabelStyle, DetailCell, Section, When, EmptyCell, HoverTr, SkeletonRows, TableSurface, TypeBadge, matchesStatus, statusLabel, statusTone } from "../../components/ui";
import { Facts, PanelBar, PanelStack, Sheet, SheetColumn, StatusStrip, StripFact, StripRow, StripState } from "../../components/panelParts";
import { KindTag, dot, rowStyle } from "../../components/receivesParts";
import { RunReferences, useRunReferences } from "../../components/ReferenceBindings";
import { CalendarFilterSelect } from "../scheduling/CalendarFilterSelect";
import { RunLog, TailingChip } from "./RunLog";
import { RunNotesCell, RunNotesPanel } from "./RunNotes";
import { RefreshScope } from "../../components/RefreshScope";
import { setupActionWords } from "../scopes/setupWords";
import { freezesWords, type FreezeOverrideRecord } from "../freezes/freezeWords";
import { fmtStamp, fmtStampFull } from "../../utils/datetime";
import { TRIGGERED_BY, TRIGGER_WORDS, inWorkflow, isFailed, runTrigger, type TriggerFilter } from "../../components/runVocabulary";
import { Reason } from "../../components/Reason";
import { shortId } from "../../utils/ids";
import { byCount } from "../../utils/words";

interface Run {
  /** 2.7.0 — the job's own target groups this run was limited to; absent on a run with none. */
  targetGroups?: string[];
  traceId: string;
  jobId?: number;
  // R2-1 — the job's permanent identity, frozen at enqueue; NULL on rows the
  // backfill could not attribute. R2F-3 keys the name badge on it.
  jobUid?: string | null;
  jobName?: string;
  /** 2.7.1 NM-Q2: the job's name now, when it was renamed after this run. */
  jobNameNow?: string;
  /** 2.5.8 SC-19: a scope's setup run, which has no job behind it. */
  setupAction?: string;
  /** 2.5.9 FO-6: started during a freeze: who, why, and which freezes. */
  freezeOverride?: FreezeOverrideRecord;
  /** 2.5.8 SC6d: the SSH certificates the run was issued (the detail only). */
  sshCertificates?: {
    at: string;
    purpose: string;
    issuer: string;
    caFingerprint: string;
    serial: string;
    keyId: string;
    principals: string[];
    sourceAddresses: string[];
    validAfter: string;
    validBefore: string;
    runnerName?: string;
    revokedAt?: string;
    revokedBy?: string;
  }[];
  /** Whose run it is (its owner agency's id): where its job is opened. */
  ownerAgency?: string | null;
  /** 2.5.2 OP-2 — who to call: the job's annotation, on the detail only. */
  annotation?: { contact: string; critical: boolean; agencyContact?: string };
  /** 2.5.2 OP-18 — the run's notes in brief, on the list, only when it has some. */
  notes?: { acknowledged: boolean; count: number };
  // The run's FROZEN agency snapshot (what it actually ran for), not live
  // membership — so a historical row keeps saying whose run it was.
  agencies?: string[];
  type?: string;
  kind?: string | null;
  scope?: string;
  executor?: string | null;
  // RT — the runner pin frozen on the run (intent), distinct from the runner
  // that claimed it (outcome). Null/absent ⇒ the run was not pinned.
  runnerTag?: string | null;
  status?: string;
  statusReason?: string | null;
  statusReasonText?: string;
  // CAL — the STRUCTURED provenance of a calendar suppression. The ?calendar=
  // filter matches on this column, never on statusReason's wording, so a copy
  // edit to the message can never break the audit query.
  suppressedByCalendar?: string | null;
  manual?: boolean;
  triggeredBy?: string | null;
  scheduleName?: string | null;
  killedBy?: string | null;
  // RX-17 — the durable because-of link: the run whose completion CAUSED this
  // one. Null on every run not produced by a reaction, which is every run that
  // existed before reactions.
  reactedToRunId?: string | null;
  reactionDepth?: number | null;
  triggerKind?: string | null;
  runnerId?: string | null;
  /** The name of the runner that took the run — the run's own copy, kept after the runner is gone. */
  runnerName?: string | null;
  workflowTraceId?: string | null;
  /** 2.7.2 — the workflow whose step it was, by the name it ran under. */
  workflowName?: string | null;
  queuedAt?: string | null;
  startedAt?: string | null;
  completedAt?: string | null;
  durationMs?: number | null;
  exitCode?: number | null;
  /** SL-3 — when the S3 archive sweep verified this run's log in the bucket; null until then. */
  logArchivedAt?: string | null;
  overrides?: {
    env?: Record<string, string>;
    hosts?: string[];
    scope?: string;
    executor?: string;
    // Run-input audit (20260724-job-run-update.md). promptWarnings is server-derived —
    // required inputs that were empty in the effective env at trigger time (UDV4/UDV6).
    // promptAnswers/promptAcknowledged are operator-supplied (T2.4) and describe how the
    // operator arrived at the run, which is what makes a third-party-requested run
    // defensible after the fact.
    promptWarnings?: string[];
    promptAnswers?: Record<string, string>;
    promptAcknowledged?: boolean;
    // CA — per-run "connect as" identity (names only: a username and a stored
    // SSH credential LABEL; key material never reaches this envelope).
    sshUser?: string;
    sshCredential?: string;
    // M3/RP — targeting the operator supplied at trigger time.
    groups?: string[];
    ansibleLimit?: string;
    // Phase 3 (RP-15) — advanced ansible options. ansibleCheck is the one that
    // changes what the run MEANS: it was a dry run, and nothing was applied.
    ansibleCheck?: boolean;
    ansibleDiff?: boolean;
    ansibleTags?: string[];
    ansibleSkipTags?: string[];
    ansibleVerbosity?: number;
    ansibleBecome?: boolean;
    ansibleBecomeUser?: string;
    ansibleExtraVars?: Record<string, string>;
  } | null;
}

/** 2.7.2 — the workflow run a step's run belongs to, opened on its own tab in its agency. */
export function WorkflowRunLink({ run }: { run: Pick<Run, "workflowTraceId" | "workflowName" | "ownerAgency"> }) {
  const q = new URLSearchParams({ tab: "workflow-runs", trace: run.workflowTraceId ?? "" });
  if (run.ownerAgency) q.set("agency", run.ownerAgency);
  return (
    <Link to={`/runs?${q.toString()}`} style={{ color: c.primary, textDecoration: "none" }} title="Open the workflow's run">
      {run.workflowName || "a workflow"}
    </Link>
  );
}

// RX-17 — the forward because-of link. A reaction-fired run names its cause, and
// the link pivots History to that run rather than describing it: an operator
// following a cascade backwards wants the upstream's own row, with its log.
export function ReactionCauseLink({ runId, depth }: { runId: string; depth: number }) {
  const q = encodeURIComponent(runId);
  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
      {/* Two links, because reacted_to_run_id records the upstream's ID but not
          its KIND, and a reaction can be fired by either. A single link into the
          jobs table would dead-end on every workflow-caused run — showing an
          empty table rather than admitting it looked in the wrong place. */}
      <Link
        to={`/runs?trace=${q}`}
        style={{ fontFamily: c.mono, color: c.primary, textDecoration: "none" }}
        title="Open the JOB run whose completion caused this one"
      >
        {shortId(runId)}
      </Link>
      <Link
        to={`/runs?tab=workflow-runs&trace=${q}`}
        style={{ fontSize: c.fontXs, color: c.primary, textDecoration: "none" }}
        title="If the cause was a workflow run, it is on the Workflow Runs tab"
      >
        (as workflow run)
      </Link>
      {depth > 1 && (
        <span
          style={{ fontSize: c.fontXs, color: c.textMuted }}
          title="How many reaction hops produced this run. A chain is capped at a fixed depth, which is the backstop for cycles no static check can see."
        >
          hop {depth} of the chain
        </span>
      )}
    </span>
  );
}

// RX-17 — the REVERSE direction. A run has no list of its children (that fact is
// owned by each child), so this is a pivot into the filtered list rather than a
// count rendered here: showing "3 runs" would need a per-row query on every page.
//
// TWO links, because a reaction can fire either kind and the two live on
// different History tabs. One link would answer half the graph while looking
// like it answered all of it — a workflow started by this run would simply not
// appear, with nothing saying so.
export function TriggeredRunsLink({ runId }: { runId: string }) {
  const q = encodeURIComponent(runId);
  const link = { color: c.primary, textDecoration: "none" } as const;
  return (
    <span style={{ display: "inline-flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
      <Link to={`/runs?reactedTo=${q}`} style={link} title="Jobs this run set off through a reaction (none unless one watches it)">
        Jobs
      </Link>
      <span style={{ color: c.textMuted }}>·</span>
      <Link
        to={`/runs?tab=workflow-runs&reactedTo=${q}`}
        style={link}
        title="Workflows this run set off through a reaction (none unless one watches it)"
      >
        Workflows
      </Link>
    </span>
  );
}

// A run that proceeded with a declared REQUIRED input left empty. Server-derived, so
// this is trustworthy for audit — an operator's acknowledgment never suppresses it.
const unfilledInputs = (r?: Run | null): string[] => r?.overrides?.promptWarnings ?? [];

const TYPES = ["All", ...RUN_TYPES];

// Canonical Result vocabulary (V1.1-4). The dropdown shows these labels and
// `matchesStatus` folds the wire aliases behind each one, so a row can never
// carry a label its own filter excludes (F-3). No "Cancelled" here: cancellation
// is a *workflow-run* display status — the runs.status CHECK has no such value
// (migration 260) — so an option for it on this tab could never match a row.
// The Workflow Runs filter is where it belongs, and F-1 gave it one.
const RESULTS = ["All", ...["success", "warning", "danger", "skipped", "queued", "running"].map((s) => statusLabel(s))];

// RX-22 — the "stopped by a human" filter's two-way label/wire mapping. The wire
// values are the ?stopped= booleans the server reads (killedBy IS NOT NULL / IS
// NULL); "" is unfiltered. Kept as one pair of tables so the option list, the
// current selection and the URL round-trip cannot disagree.
const STOPPED_ALL = "All";
const STOPPED_LABELS: Record<string, string> = {
  "": STOPPED_ALL,
  true: "Stopped by a human",
  false: "Not stopped",
};
const STOPPED_WIRE: Record<string, string> = Object.fromEntries(
  Object.entries(STOPPED_LABELS).map(([wire, label]) => [label, wire]),
);

// RX-17 — "how was this run caused?", which is orthogonal to how it ended. The
// wire values are runs.trigger_kind; normalising on read means a hand-edited
// ?triggerKind=nonsense reads as unfiltered rather than silently returning
// nothing while the control claims "All".
const TRIGGER_ALL = "All";
// 2.7.2 (F2): the shared words (runVocabulary), Setup run among them.
const TRIGGER_LABELS: Record<string, string> = { "": TRIGGER_ALL, ...TRIGGER_WORDS };
const TRIGGER_WIRE: Record<string, string> = Object.fromEntries(
  Object.entries(TRIGGER_LABELS).map(([wire, label]) => [label, wire]),
);
const TRIGGER_WIRE_SET = new Set(Object.keys(TRIGGER_LABELS).filter(Boolean));

// Deep-link (?result=…) → canonical Result filter (V1.1-6: the Dashboard
// "Failed (24h)" tile links to /runs?result=fail). statusLabel already folds
// every alias a caller could send (fail/failed → Failed, ok → Success), so this
// is a lookup into RESULTS rather than a third copy of the alias table.
const resultFromParam = (raw: string): string => {
  const label = statusLabel(raw.toLowerCase());
  return RESULTS.includes(label) ? label : "All";
};

// Default column widths (px) so table-layout:fixed has a sensible starting point
// before the user drags (V1.1-7). Stored overrides come from useColumnWidths.
// CO-4 — the Job Name cell carried FOUR inline chips whose style objects were
// byte-identical apart from the tone, repeated in full each time. Lifting the
// spec out of the row made the duplication impossible to miss; one component,
// two tones.
function RunChip({ title, label, tone = "info" }: { title: string; label: string; tone?: "info" | "warning" }) {
  const col = tone === "warning" ? c.warning : c.info;
  return (
    <span
      title={title}
      style={{
        marginLeft: 8,
        fontSize: c.fontXs,
        fontWeight: 600,
        padding: "2px 7px",
        borderRadius: c.radiusChip,
        background: `${col}1a`,
        color: col,
        border: `1px solid ${col}30`,
        whiteSpace: "nowrap",
      }}
    >
      {label}
    </span>
  );
}

// 2.7.2: the shortened trace ID with its copy icon needs 130 (at 110 the icon
// lay on the Type icon) and "Not acknowledged" needs 150; Type is an icon.
// The defaults add up to 1340, what a 1600px window gives the table.
const COL_W: Record<string, number> = {
  job: 210,
  trace: 130,
  type: 70,
  runner: 130,
  schedule: 120,
  started: 180,
  completed: 180,
  user: 140,
  duration: 100,
  status: 110,
  notes: 150,
};

// Sortable columns (TS-5/TS-23, the sorting-update plan). serverSide: the
// keys go to GET /runs as ?sort=&order= and the DATABASE orders the whole
// dataset before pagination — clicking "Duration ▲" now gives the shortest run
// in the filtered set, not on the current page. The server ranks Result by
// severity (worst first ascending, TS-Q5), so `get`/`type` here only describe
// the columns for the header affordance; no client re-sort happens.
const SORT_COLS: SortColumn<Run>[] = [
  { key: "job", get: (r) => r.jobName, type: "text" },
  { key: "type", get: (r) => r.type, type: "text" },
  { key: "runner", get: (r) => r.runnerName, type: "text" },
  { key: "schedule", get: (r) => r.scheduleName, type: "text" },
  { key: "started", get: (r) => r.startedAt, type: "date" },
  { key: "completed", get: (r) => r.completedAt, type: "date" },
  { key: "user", get: (r) => r.triggeredBy, type: "text" },
  { key: "duration", get: (r) => r.durationMs, type: "number" },
  { key: "status", get: (r) => r.status, type: "text" },
];

export function ExecutionsTab() {
  const [searchParams, setSearchParams] = useSearchParams();
  const [search, setSearchRaw] = useState("");
  const [type, setTypeRaw] = useState("All");
  const [status, setStatusRaw] = useState(() => resultFromParam(searchParams.get("result") ?? ""));
  // CS-2 — `?job=` arrives from the Dashboard's Current Status rows and filters
  // to one job's complete run record. Read once into state, like `result`: the
  // URL seeds the filter, and the chip below owns it from then on.
  //
  // Applied SERVER-side (the query below), not by seeding the search box. The
  // free-text search is within-page refinement, so a job whose runs sit past
  // page 1 would render a confidently wrong "No matching runs" — and the pager
  // would still be counting every run in the system.
  const [jobFilter, setJobFilterRaw] = useState(() => searchParams.get("job") ?? "");
  // R2F-3 — the IDENTITY pivot, alongside the name filter above. Surfaces that
  // know which job they mean (the Dashboard's attention tiles) link by uid, so
  // following one from a department whose job name is shared does not sweep in
  // the other department's runs. Read straight from the URL and never edited
  // here: it is only ever set by following such a link.
  //
  // R2F-Q2: `?job=` stays what it says it is — an honest NAME filter, whose
  // results may span two same-named jobs. The rows carry their own badges.
  const jobUidFilter = searchParams.get("jobUid") ?? "";
  // CAL-29 — "every run suppressed by federal-holidays this fiscal year" in one
  // click. Server-side, like `job` and for the same reason: a client-side pass
  // over one page would confidently miscount the audit answer.
  const [calendarFilter, setCalendarFilterRaw] = useState(() => searchParams.get("calendar") ?? "");
  // RX-22 — "stopped by a human", server-side and orthogonal to Result. It has
  // to be its own control rather than a Result option: a dispositioned stop can
  // carry ANY status, so "stopped" is not a value Result could hold without
  // lying about the run's outcome. The two compose — Result=Success plus this
  // answers "what did we stop and then call fine?".
  // Normalised on read, NOT taken raw: the request below sends stopped=false for
  // any non-empty value that isn't exactly "true", while the control would still
  // render "All" — so a shared or hand-edited ?stopped=1 would silently hide
  // every operator-stopped run behind a filter the UI claims is off. Only the
  // two values the wire defines survive; anything else means unfiltered.
  // RX-17 — "show me everything a cascade produced". Its own control rather
  // than a Result option for the same reason `stopped` is: how a run was CAUSED
  // is orthogonal to how it ended.
  // RX-17 — the reverse because-of pivot. Read straight from the URL each
  // render rather than held in state: it is only ever set by following a link,
  // and mirroring it through state would let the two disagree after a Back.
  const reactedTo = searchParams.get("reactedTo") ?? "";
  // RX-17 — the forward pivot's landing spot: one run, by trace id.
  // Not a workflow run's: this tab stays mounted while Workflow Runs is shown.
  const traceFocus = (searchParams.get("tab") ?? "executions") === "executions" ? (searchParams.get("trace") ?? "") : "";
  // 2.4.4 (SW-8) — the list is the agency in use's; a link to another agency's
  // run (an alert, a notice, a colleague) switches to its agency. Reading the
  // one run is not narrowed, and says whose it is.
  const [traceOwner, setTraceOwner] = useState<string | undefined>(undefined);
  useEffect(() => {
    if (!traceFocus) return;
    let cancelled = false;
    void api.GET("/runs/{traceId}", { params: { path: { traceId: traceFocus } } }).then((res) => {
      const owner = (res.data as { ownerAgency?: string } | undefined)?.ownerAgency;
      if (!cancelled && owner) setTraceOwner(owner);
    });
    return () => {
      cancelled = true;
    };
  }, [traceFocus]);
  useEnsureAgency(traceOwner);
  const [triggerFilter, setTriggerFilterRaw] = useState(() => {
    const raw = searchParams.get("triggerKind");
    return raw && TRIGGER_WIRE_SET.has(raw) ? raw : "";
  });
  const [stoppedFilter, setStoppedFilterRaw] = useState(() => {
    const raw = searchParams.get("stopped");
    return raw === "true" || raw === "false" ? raw : "";
  });
  const [expanded, setExpanded] = useState<string | null>(null);
  const pager = usePager();
  const cw = useColumnWidths("history-executions");

  // TS-23: serverSide — the hook owns only the header state (carets/aria/
  // persistence); the DATABASE does the ordering via ?sort=&order= below, so
  // the rows array passed here is irrelevant and a sort change refetches from
  // page 1. This replaces the old page-scoped client sort.
  const sort = useTableSort<Run>([], SORT_COLS, { key: "started", dir: "desc" }, {
    tableId: "history-executions",
    serverSide: true,
    onChange: () => pager.setPage(0),
  });

  // Server-side paging (PP-H7): fetch only the current page so older history
  // stays reachable past the former 200-row cap. `type` is sent to the server so
  // the total/paging reflect it; Result + free-text search refine the current
  // page only (no server param yet — labeled below).
  const { data, error, loading } = useGet<unknown>(
    () =>
      api.GET("/runs", {
        params: {
          query: {
            page: pager.page + 1,
            pageSize: pager.pageSize,
            ...(type !== "All" ? { type: type as "bash" | "ansible" | "terraform" | "powershell" | "perl" | "python" } : {}),
            // Exact job_name equality server-side, so totalItems and the pager
            // describe the filtered set rather than the whole table.
            ...(jobFilter ? { job: jobFilter } : {}),
            ...(jobUidFilter ? { jobUid: jobUidFilter } : {}),
            // CAL-29 — "*" matches any calendar suppression; a name matches one.
            ...(calendarFilter ? { calendar: calendarFilter } : {}),
            // RX-22 — killedBy IS NOT NULL / IS NULL, server-side so the pager
            // and totals describe the filtered set.
            ...(stoppedFilter ? { stopped: stoppedFilter === "true" } : {}),
            ...(triggerFilter ? { triggerKind: triggerFilter as TriggerFilter } : {}),
            // RX-17, the reverse link — "what did this run trigger?". Set only
            // by following a because-of link, never by a control: it is a
            // pivot, not a filter an operator composes.
            ...(reactedTo ? { reactedTo } : {}),
            ...(traceFocus ? { trace: traceFocus } : {}),
            // TS-23: the dataset-wide sort. "started desc" matches the endpoint
            // default; sent explicitly so the header state and the wire agree.
            ...(sort.sortKey
              ? {
                  sort: sort.sortKey as "job" | "type" | "runner" | "schedule" | "started" | "completed" | "user" | "duration" | "status",
                  order: sort.sortDir,
                }
              : {}),
          },
        },
      }),
    [pager.page, pager.pageSize, type, jobFilter, jobUidFilter, calendarFilter, stoppedFilter, triggerFilter, reactedTo, traceFocus, sort.sortKey, sort.sortDir],
  );
  const pg = paged<Run>(data);
  const items = pg.items;
  // R2F-3 — two departments may own a job of the same name, so a history row
  // showing the bare name can be either. The badge appears only when THIS page
  // actually contains both, which is also why it cannot leak the existence of a
  // job the viewer's scope filter removed.
  const jobLabel = useNameDisambiguator(items, (r) => ({ uid: r.jobUid, name: r.jobName, agencies: r.agencies }));

  const setSearch = (v: string) => {
    setSearchRaw(v);
    pager.setPage(0);
  };
  const setType = (v: string) => {
    setTypeRaw(v);
    pager.setPage(0);
  };
  const setStatus = (v: string) => {
    setStatusRaw(v);
    pager.setPage(0);
  };
  // Mirrored into the URL so an audit answer is a shareable link, and so the
  // back button undoes it (?calendar= also seeds it, like ?job=).
  const setCalendarFilter = (v: string) => {
    setCalendarFilterRaw(v);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (v) next.set("calendar", v);
        else next.delete("calendar");
        return next;
      },
      { replace: true },
    );
    pager.setPage(0);
  };
  // RX-22 — mirrored into the URL for the same reason as the calendar filter:
  // "everything a human stopped last quarter" is an audit answer, and an audit
  // answer has to be a shareable link.
  const setTriggerFilter = (v: string) => {
    setTriggerFilterRaw(v);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (v) next.set("triggerKind", v);
        else next.delete("triggerKind");
        return next;
      },
      { replace: true },
    );
    pager.setPage(0);
  };
  const setStoppedFilter = (v: string) => {
    setStoppedFilterRaw(v);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        if (v) next.set("stopped", v);
        else next.delete("stopped");
        return next;
      },
      { replace: true },
    );
    pager.setPage(0);
  };
  // Clearing the job filter drops `job` from the URL too, or a refresh (or the
  // back button) would resurrect a filter the operator just dismissed.
  const clearJobFilter = () => {
    setJobFilterRaw("");
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete("job");
        return next;
      },
      { replace: true },
    );
    pager.setPage(0);
  };
  // VU-14 — the empty state needs to tell "nothing has ever run" apart from "the
  // filters excluded everything", and offer the filters back in the second case.
  const filtersActive = !!search || type !== "All" || status !== "All" || !!jobFilter || !!calendarFilter || !!stoppedFilter || !!triggerFilter || !!reactedTo || !!traceFocus;
  // ONE setSearchParams call, deliberately. react-router's functional updater is
  // handed the CURRENT render's searchParams, not a pending accumulation
  // (useSearchParams → nextInit(searchParams)), so calling the three individual
  // clearers back-to-back would have each compute from the same base and the
  // last navigate would win — clearing the grid while leaving ?calendar= and
  // ?stopped= in the URL for a refresh or the Back button to resurrect.
  const clearFilters = () => {
    setSearchRaw("");
    setTypeRaw("All");
    setStatusRaw("All");
    setCalendarFilterRaw("");
    setStoppedFilterRaw("");
    setTriggerFilterRaw("");
    setJobFilterRaw("");
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete("calendar");
        next.delete("stopped");
        next.delete("triggerKind");
        next.delete("reactedTo");
        next.delete("trace");
        next.delete("job");
        return next;
      },
      { replace: true },
    );
    pager.setPage(0);
  };

  // Within-page refinement (Result grouping + free-text search have no server
  // param yet — H7-S1/S2). `type` is already applied server-side.
  const q = search.toLowerCase();
  const filtered = items.filter(
    (r) =>
      (!q ||
        (r.jobName ?? "").toLowerCase().includes(q) ||
        (r.jobNameNow ?? "").toLowerCase().includes(q) ||
        r.traceId.toLowerCase().includes(q)) &&
      matchesStatus(status, r.status),
  );

  // The server returned this page already ordered (TS-23); the Result/search
  // refinement above only removes rows, never reorders them.
  const pageRows = filtered;

  // Header cell: a resizable <th> (V1.1-7) that doubles as a sort toggle when a
  // sort key is given. The resize handle stops propagation so dragging never sorts.
  // CO-4 — the column spec replaces this view's headCell/fixedCell pair. The
  // SORT here is server-side (TS-23): the keys go to GET /runs as ?sort=&order=
  // and the database orders the whole run history before pagination. Column
  // order and visibility below are presentation and stay client-side — never
  // re-sort a server-ordered page here, because the two collations can disagree
  // and rows would shear between pages.
  const cols = useTableColumns<Run>("history-executions", [
    {
      key: "job",
      label: "Job Name",
      sortKey: "job",
      width: COL_W.job,
      pin: "first",
      tdStyle: { fontWeight: 600, overflow: "hidden", textOverflow: "ellipsis" },
      cell: (r) => (
        <>
          {r.setupAction ? `Setup: ${setupActionWords(r.setupAction)}` : jobLabel(r) || <EmptyCell />}
          {r.jobNameNow && (
            <RunChip title={`Ran as ${r.jobName ?? "—"}; the job is called ${r.jobNameNow} now`} label={`now ${r.jobNameNow}`} />
          )}
          {r.workflowTraceId && <RunChip title={`${r.workflowName ? `A step of the workflow ${r.workflowName}` : "A step of a workflow"} (run ${r.workflowTraceId})`} label={inWorkflow([r])} />}
          {/* 2.5.9 FO-6: started through a freeze, by a person, with a reason. */}
          {r.freezeOverride && (
            <RunChip
              tone="warning"
              title={`Started during ${freezesWords(r.freezeOverride.freezes)} by ${r.freezeOverride.by}: ${r.freezeOverride.reason}`}
              label="During a freeze"
            />
          )}
          {r.kind === "ssh-test" && <RunChip title="SSH connection test" label="Test" />}
          {/* RP — a --check run is a REHEARSAL: it records success/failure like
              any other run, so without this badge a dry run is indistinguishable
              from the deploy it rehearsed. Info-tinted, not warning: a check run
              is a deliberate act, not a problem. */}
          {r.overrides?.ansibleCheck && (
            <RunChip title="Check mode — a dry run: ansible reported what would change and applied nothing." label="Check" />
          )}
          {/* T2.3 — spot an affected run without expanding every row. */}
          {unfilledInputs(r).length > 0 && (
            <RunChip
              tone="warning"
              title={`Ran with ${unfilledInputs(r).length} required input${byCount(unfilledInputs(r).length, "", "s")} unfilled: ${unfilledInputs(r).join(", ")}`}
              label={`⚠ ${unfilledInputs(r).length} unfilled`}
            />
          )}
        </>
      ),
    },
    { key: "trace", label: "Trace ID", width: COL_W.trace, cell: (r) => <TraceId id={r.traceId} /> },
    {
      key: "type",
      label: "Type",
      sortKey: "type",
      width: COL_W.type,
      fixed: true,
      cell: (r) =>
        r.kind === "ssh-test" ? <span style={{ color: c.textSec, fontSize: c.fontSm }}>Test</span> : r.type ? <TypeBadge type={r.type} /> : <EmptyCell />,
    },
    // LR-50 — which runner took the run, where the Executor column was. The key
    // is new on purpose: a stored column order that names "executor" drops it
    // and gets this one at its default place (the CO-Q10 merge).
    { key: "runner", label: "Runner", sortKey: "runner", width: COL_W.runner, cell: (r) => <RunnerCell executor={r.executor} runnerName={r.runnerName} /> },
    {
      key: "schedule",
      label: "Schedule",
      sortKey: "schedule",
      width: COL_W.schedule,
      tdStyle: { color: c.textSec, fontSize: c.fontSm, overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" },
      cell: (r) => r.scheduleName || <EmptyCell />,
    },
    { key: "started", label: "Started", sortKey: "started", width: COL_W.started, fixed: true, tdStyle: { color: c.textSec, fontSize: c.fontSm }, cell: (r) => fmtStamp(r.startedAt) },
    // 2.6.2 — hidden until asked for: Started and Duration say the same.
    { key: "completed", label: "Completed", sortKey: "completed", width: COL_W.completed, fixed: true, defaultHidden: true, tdStyle: { color: c.textSec, fontSize: c.fontSm }, cell: (r) => fmtStamp(r.completedAt) },
    {
      key: "user",
      label: TRIGGERED_BY,
      sortKey: "user",
      width: COL_W.user,
      tdStyle: { color: c.textSec, fontSize: c.fontSm, overflow: "hidden", textOverflow: "ellipsis" },
      // 2.7.2 (F2): how the run was started, in the shared words (it said
      // "Cronomicon" for every run a person did not start).
      cell: (r) => {
        const by = runTrigger({ kind: r.triggerKind, by: r.triggeredBy, schedule: r.scheduleName, setup: r.setupAction, workflow: r.workflowName });
        return <span title={by}>{by}</span>;
      },
    },
    {
      key: "duration",
      label: "Duration",
      sortKey: "duration",
      width: COL_W.duration,
      fixed: true,
      tdStyle: { ...mono(), fontSize: c.fontSm, textAlign: "right" },
      cell: (r) => fmtDuration(r.durationMs),
    },
    // 2.5.2 OP-18 — whether someone has the run in hand, and how many notes.
    { key: "notes", label: "Notes", width: COL_W.notes, fixed: true, cell: (r) => <RunNotesCell notes={r.notes} status={r.status} /> },
    // 2.6.2 — Result is what a run's row is read for, and it was the last of
    // 1,520px of columns: off screen, behind a sideways scroll, on any window
    // narrower than about 1,800px. It is last by default and sticks to the
    // table's right edge while it is last. It is NOT pinned: the reader may
    // move or hide it (the owner, 2026-12-16), so a browser with a stored
    // order keeps Result where that order has it.
    {
      key: "status",
      label: "Result",
      sortKey: "status",
      width: COL_W.status,
      fixed: true,
      stick: "end",
      cell: (r) => (
        <span style={{ display: "inline-flex", alignItems: "center", gap: 6, flexWrap: "wrap" }}>
          <StatusBadge status={r.status} />
          {isRunnerLost(r.status, r.statusReason) && <LostBadge />}
          {/* RX-23 — a dispositioned stop can carry ANY status, including
              success, so the status badge alone no longer says whether a human
              ended the run. */}
          {r.killedBy && <StoppedBadge by={r.killedBy} />}
        </span>
      ),
    },
  ]);

  return (
    <div>
      <div style={filterBar}>
        <SearchInput value={search} onChange={setSearch} placeholder="Search this page by job or trace ID…" />
        <FilterSelect label="Type" value={type} options={TYPES} onChange={setType} />
        <FilterSelect label="Result" value={status} options={RESULTS} onChange={setStatus} />
        {/* RX-22 — its own control, deliberately not a Result option: a stop can
            be recorded as any status, so "stopped" is orthogonal to outcome
            rather than one of the outcomes. */}
        {/* RX-17 — how the run was CAUSED. Its own control, because a reaction
            can produce a run of any result and "why did this run?" is the
            question the implicit reaction graph otherwise leaves unanswerable. */}
        <FilterSelect
          label={TRIGGERED_BY}
          value={TRIGGER_LABELS[triggerFilter] ?? TRIGGER_ALL}
          options={Object.values(TRIGGER_LABELS)}
          onChange={(v) => setTriggerFilter(TRIGGER_WIRE[v] ?? "")}
        />
        <FilterSelect
          label="Stopped"
          value={STOPPED_LABELS[stoppedFilter] ?? STOPPED_ALL}
          options={Object.values(STOPPED_LABELS)}
          onChange={(v) => setStoppedFilter(STOPPED_WIRE[v] ?? "")}
        />
        <CalendarFilterSelect value={calendarFilter} onChange={setCalendarFilter} />
        {/* RX-17 — the reverse because-of pivot, arrived at by following a link
            rather than set here. Same rule as the job chip: a server-side filter
            the operator did not choose on this page must be visible and
            reversible, or the short table has no stated reason. */}
        {(reactedTo || traceFocus) && (
          <RunPivotChip reactedTo={reactedTo} trace={traceFocus} onClear={() => pager.setPage(0)} />
        )}
        {/* CS-2 — a server-side filter the operator did not set from this page
            must be visible and reversible here. Without the chip, arriving from
            the Dashboard shows a short table with no stated reason. */}
        {jobFilter && (
          <span
            data-testid="job-filter-chip"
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
            <span style={{ color: c.textSec }}>Job:</span>
            <strong style={{ fontWeight: 600 }}>{jobFilter}</strong>
            <button
              onClick={clearJobFilter}
              aria-label={`Clear the ${jobFilter} job filter`}
              title="Show runs from every job"
              style={{
                border: "none",
                background: "transparent",
                color: c.textSec,
                cursor: "pointer",
                fontSize: c.fontSm,
                lineHeight: 1,
                padding: 0,
              }}
            >
              ✕
            </button>
          </span>
        )}
        <ColumnsMenu cols={cols} cw={cw} />
      </div>
      {loading && <div style={{ padding: 16 }}><SkeletonRows rows={5} /></div>}
      {error && <ErrorMsg msg={error} />}
      {!loading && !error && (
        <TableSurface>
          <table style={{ width: "100%", borderCollapse: "collapse", fontSize: c.fontSm, tableLayout: "fixed" }}>
            <thead>
              <TableHead columns={cols.visible} sort={sort} cw={cw} thStyle={th} />
            </thead>
            <tbody>
              {/* VU-14 — a filtered-empty table offers the filter back, not a
                  record to create; a genuinely empty one points at where runs
                  come from. `type` is server-side, so an all-filters-off page
                  with no rows is the only honest "nothing recorded yet". */}
              {pageRows.length === 0 &&
                (items.length === 0 && !filtersActive ? (
                  <EmptyRow
                    colSpan={cols.visible.length}
                    title="No runs recorded yet"
                    hint="Every job run lands here, newest first."
                    action={
                      <Link to="/jobs" style={{ textDecoration: "none" }}>
                        <Btn small>Go to Jobs</Btn>
                      </Link>
                    }
                  />
                ) : (
                  <EmptyRow
                    colSpan={cols.visible.length}
                    title="No matching runs"
                    hint={
                      jobFilter
                        ? `No run matches the current filters. ${jobFilter} may not have run yet.`
                        : "No run on this page matches the current search, type, or result."
                    }
                    action={<Btn small onClick={clearFilters}>Clear filters</Btn>}
                  />
                ))}
              {pageRows.map((r) => (
                <Fragment key={r.traceId}>
                  <HoverTr
                    onClick={() => setExpanded(expanded === r.traceId ? null : r.traceId)}
                    tint={expanded === r.traceId ? c.primaryBg : undefined}
                    hoverTint={expanded === r.traceId ? c.primaryBg : c.panelHover}
                    style={{
                      borderBottom: `1px solid ${c.border}`,
                      opacity: r.status === "skipped" ? 0.55 : 1,
                    }}
                  >
                    {renderCells(cols.visible, r, { base: td })}
                  </HoverTr>
                  {expanded === r.traceId && (
                    <tr style={{ borderBottom: `1px solid ${c.border}` }}>
                      <DetailCell colSpan={cols.visible.length} padding="10px 16px 18px" background={c.primaryBg}>
                        <RefreshScope>
                        <RunDetail traceId={r.traceId} />
                        </RefreshScope>
                      </DetailCell>
                    </tr>
                  )}
                </Fragment>
              ))}
            </tbody>
          </table>
          <Pager pager={pager} page={pager.page} total={pg.totalItems} noun="runs" shown={pageRows.length} />
        </TableSurface>
      )}
    </div>
  );
}

/** Drill-in: full run record + redacted log, fetched on expand. Polls the run
 * record while it is still queued/running (the useLiveGet idiom) so the header
 * fields settle and RunLog's `active` actually flips off at terminal — with a
 * one-shot useGet, a drawer opened mid-run would tail forever. */
export function RunDetail({ traceId }: { traceId: string }) {
  const detail = useLiveGet<Run>(
    () => api.GET("/runs/{traceId}", { params: { path: { traceId } } }),
    [traceId],
    (d) => d?.status === "running" || d?.status === "queued",
  );
  const d = detail.data;
  const runRefs = useRunReferences(traceId);

  return (
    // 2.7.2: in the job panel's format (panelParts.tsx).
    <PanelStack>
      <PanelBar
        actions={
          d?.jobUid && (
            <BtnLink to={definitionHref("job", d.jobUid, d.ownerAgency)}>Open job</BtnLink>
          )
        }
      >
        {d && (
          <>
            {(d.setupAction || d.jobName) && (
              <strong style={{ color: c.text, marginRight: 10 }}>{d.setupAction ? `Setup: ${setupActionWords(d.setupAction)}` : d.jobName}</strong>
            )}
            {d.jobNameNow && (
              <span style={{ marginRight: 10 }}>
                called {d.jobNameNow} now; this run was made as {d.jobName}
              </span>
            )}
            <CopyText text={d.traceId} />
          </>
        )}
      </PanelBar>
      {detail.loading && <Loading />}
      {/* On a sheet: danger ink is under 4.5:1 on the row's dark tint. */}
      {detail.error && <Sheet><ErrorMsg msg={detail.error} /></Sheet>}
      {d && (
        <StatusStrip>
          {/* E-4: statusLabel, not the wire value. The reason in words, a stored
              code in its tooltip (P12-2). */}
          <StripState
            tone={statusTone(d.status).color}
            title={
              <span style={{ display: "inline-flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
                {statusLabel(d.status)}
                {isRunnerLost(d.status, d.statusReason) && <LostBadge />}
                {/* RX-23/RX-5 — killedBy is the provenance half of a disposition:
                    the status says what it was recorded as, this says a human did
                    it. Naming them here is the detail view's job. */}
                {d.killedBy && <StoppedBadge by={d.killedBy} />}
              </span>
            }
          >
            <When iso={d.startedAt ?? d.queuedAt} />
            {d.durationMs != null && <>, took {fmtDuration(d.durationMs)}</>}
            {d.killedBy && <div>Stopped by {d.killedBy}</div>}
            {d.statusReason && (
              <div style={{ color: c.textSec, marginTop: 3, overflowWrap: "anywhere" }}>
                <Reason stored={d.statusReason} text={d.statusReasonText} />
              </div>
            )}
          </StripState>
          {/* RX-17 — "why did this run?", answered by pointing rather than by
              prose: the run whose end set it off, or the workflow's run. */}
          <StripFact
            label={TRIGGERED_BY}
            value={
              d.reactedToRunId ? (
                <>
                  Reaction to <ReactionCauseLink runId={d.reactedToRunId} depth={d.reactionDepth ?? 0} />
                </>
              ) : d.workflowTraceId ? (
                <>
                  Workflow step of <WorkflowRunLink run={d} />
                </>
              ) : (
                runTrigger({ kind: d.triggerKind, by: d.triggeredBy, schedule: d.scheduleName, setup: d.setupAction })
              )
            }
          />
          {/* Always present, as the Executor field was: "—" is the answer for a
              run nobody has claimed, and a missing field would read as a
              missing fact. */}
          <StripFact label="Runner" value={<RunnerCell executor={d.executor} runnerName={d.runnerName} />}>
            {d.scope && <>on scope {d.scope}</>}
          </StripFact>
          <StripFact flex="1 1 100px" label="Exit code" value={<span style={{ fontFamily: c.mono, color: d.exitCode ? c.danger : undefined }}>{d.exitCode ?? "—"}</span>} />
          {/* 2.5.9 FO-6: who started it during a freeze, why, and which. */}
          {d.freezeOverride && (
            <StripRow>
              Started during {freezesWords(d.freezeOverride.freezes)} by <strong>{d.freezeOverride.by}</strong>
              {d.freezeOverride.at && <> at {fmtStampFull(d.freezeOverride.at)}</>}: {d.freezeOverride.reason}
            </StripRow>
          )}
        </StatusStrip>
      )}
      {d && (
      <Sheet columns>
        <SheetColumn>
        <Facts
          none="None"
          items={[
            { label: "Queued at", value: d.queuedAt && fmtStampFull(d.queuedAt) },
            // Not "none" on a run that has yet to start or end: not there.
            ...(d.startedAt ? [{ label: "Started at", value: fmtStampFull(d.startedAt) }] : []),
            ...(d.completedAt ? [{ label: "Completed at", value: fmtStampFull(d.completedAt) }] : []),
            // 2.5.2 OP-2 — who to call about this run.
            ...(d.annotation
              ? [
                  {
                    label: "Contact",
                    value: (d.annotation.contact || d.annotation.agencyContact || d.annotation.critical) && (
                      <RunContact contact={d.annotation.contact} critical={d.annotation.critical} agencyContact={d.annotation.agencyContact} />
                    ),
                  },
                ]
              : []),
            // RX-17 — the other direction: a reaction's coupling is invisible
            // everywhere else, and an operator mid-incident needs whichever one
            // they are standing on.
            { label: "Set off", value: <TriggeredRunsLink runId={d.traceId} /> },
            // RT-3 — the pin this run was DISPATCHED with, frozen at trigger time:
            // one is intent, the runner that took it the outcome.
            ...(d.runnerTag ? [{ label: "Pinned to runner tag", value: d.runnerTag, mono: true }] : []),
            ...(d.scheduleName ? [{ label: "Schedule", value: d.scheduleName }] : []),
            // CAL — the structured provenance of the suppression, named so the
            // audit answer is legible on the row itself and not only in the filter.
            ...(d.suppressedByCalendar ? [{ label: "Suppressed by calendar", value: d.suppressedByCalendar }] : []),
            // SL-3 — the log below may be served from the archive tier once the
            // local file is reaped; naming the moment it was copied is what lets
            // an operator trust a log that outlived its disk.
            ...(d.logArchivedAt ? [{ label: "Log archived to S3", value: fmtStampFull(d.logArchivedAt) }] : []),
          ]}
        />
        {/* What needs the column's width stands under the grid. */}
          {/* 2.5.8 SC-19: a setup run has no job; what it did and where its
              findings are. */}
          {d.setupAction && (
            <Field label="Setup run">
              {setupActionWords(d.setupAction)} on scope {d.scope || "—"}: the published setup playbook, with no job behind
              it. What it found on each host is on{" "}
              <Link to="/scopes" style={{ color: c.primary, fontWeight: 600, textDecoration: "none" }}>
                Scopes
              </Link>
              , in the scope's readiness table.
            </Field>
          )}
          {/* 2.5.8 SC6d: the certificates the run logged in with. */}
          {(d.sshCertificates ?? []).length > 0 && (
            <Field label="SSH certificates">
              {(d.sshCertificates ?? []).map((cert) => (
                <div key={cert.serial + cert.at} style={{ fontSize: c.fontSm, marginBottom: 4 }}>
                  {cert.purpose === "renewal" ? "Renewal" : "Signed"} {fmtStampFull(cert.at)} for{" "}
                  <strong>{cert.principals.join(", ") || "no login"}</strong>, valid until {fmtStampFull(cert.validBefore)}
                  {cert.sourceAddresses.length > 0 && <> from {cert.sourceAddresses.join(", ")}</>}; serial{" "}
                  <span style={{ fontFamily: c.mono, fontSize: c.fontXs }}>{cert.serial}</span>, key id{" "}
                  <span style={{ fontFamily: c.mono, fontSize: c.fontXs }}>{cert.keyId}</span>, CA{" "}
                  <span style={{ fontFamily: c.mono, fontSize: c.fontXs }}>{cert.caFingerprint}</span>
                  {cert.revokedAt && (
                    <span style={{ color: c.warning }}>
                      {" "}
                      — revoked {fmtStampFull(cert.revokedAt)}
                      {cert.revokedBy ? ` (${cert.revokedBy})` : ""}
                    </span>
                  )}
                </div>
              ))}
            </Field>
          )}
        </SheetColumn>
        {/* 2.5.2 OP4 — what a shift knew about this run. Acknowledge is offered
            where it means something: a run that failed, was stopped or lost, or
            is still running (it may be overdue). */}
        <SheetColumn>
          <RunNotesPanel
            kind="run"
            traceId={d.traceId}
            agencyId={d.ownerAgency}
            offerAck={isFailed(d.status) || d.status === "running"}
          />
        </SheetColumn>
      </Sheet>
      )}
      {/* 2.7.0 — what the run was handed, where and as whom, under the Run
          dialog's headings in the past tense (.aidata/20261216-2.7.0-vocabulary-
          alignment.md, item 4). Before, where it ran and how it logged in were
          lines under "Ad-hoc overrides", and what the script received was under
          three headings. Only what the run RECORDED is shown: its per-run
          changes, its own copy of the job's target groups, and the names of what
          was injected. A heading with nothing under it is not drawn. */}
      {d && <RunReceived d={d} refs={runRefs.refs} refsError={runRefs.error} />}
      {/* EP-8b — tail while the run is still going. `d` is the fetched detail,
          so a drawer opened on a queued run starts tailing as soon as it moves. */}
      {/* 2.7.0: folds like the sections above; folded, the log is not fetched. */}
      <Sheet>
      <Section
        title="Log output (redacted)"
        collapseId="history.log"
        mark={d?.status === "running" ? "● still running" : d?.status === "queued" ? "● waiting to start" : undefined}
        actions={d?.status === "running" || d?.status === "queued" ? <TailingChip /> : undefined}
      >
        <RunLog traceId={traceId} label="" height="wide" active={d?.status === "running" || d?.status === "queued"} />
      </Section>
      </Sheet>
    </PanelStack>
  );
}

// History's run detail: what the run received, where it ran, how it logged in
// and its Ansible options (2.7.0), the Run dialog's sections in the past tense.
// Check mode leads the whole block: it changes what the run MEANT (nothing was
// applied), so it is never one more line among the others (RP).
function RunReceived({ d, refs, refsError }: { d: Run; refs: Parameters<typeof RunReferences>[0]["refs"]; refsError?: string | null }) {
  const o = d.overrides ?? {};
  const line = (label: string, value: React.ReactNode, key?: string) => (
    <div key={key} style={{ marginBottom: 10 }}>
      <Field label={label}>{value}</Field>
    </div>
  );
  const mono = (v: string) => <code style={{ fontFamily: c.mono }}>{v}</code>;
  const unfilled = unfilledInputs(d);
  // 2.7.0: what the run was GIVEN (the merge every producer stores), with
  // what was given for this run alone told apart by the override envelope.
  // The rest is the job's, its schedule's, its workflow's or a step's: the
  // merged value cannot say which, and this does not guess.
  const given = Object.entries((d as { env?: Record<string, string> }).env ?? {}).sort(([a], [b]) => a.localeCompare(b));
  const forThisRun = new Set(Object.keys(o.env ?? {}));
  const fromWhere = d.workflowTraceId
    ? "from the job, the workflow or an earlier step"
    : d.scheduleName
      ? "from the job or its schedule"
      : "from the job";
  const tagOf = (k: string) => (forThisRun.has(k) ? "for this run" : k.startsWith("CRONOMICON_") ? "set by Cronomicon" : fromWhere);
  const received = unfilled.length > 0 || given.length > 0 || refs.length > 0 || !!refsError;
  const ranWhere =
    !!o.scope || (d.targetGroups?.length ?? 0) > 0 || (o.hosts?.length ?? 0) > 0 || (o.groups?.length ?? 0) > 0 || !!o.ansibleLimit;
  const loggedIn = !!(o.sshUser || o.sshCredential);
  const flags = [
    o.ansibleDiff ? "--diff" : "",
    (o.ansibleTags?.length ?? 0) > 0 ? `--tags ${o.ansibleTags!.join(",")}` : "",
    (o.ansibleSkipTags?.length ?? 0) > 0 ? `--skip-tags ${o.ansibleSkipTags!.join(",")}` : "",
    o.ansibleVerbosity ? `-${"v".repeat(Math.min(o.ansibleVerbosity, 4))}` : "",
    o.ansibleBecome || o.ansibleBecomeUser ? `--become${o.ansibleBecomeUser ? ` (${o.ansibleBecomeUser})` : ""}` : "",
  ].filter(Boolean);
  const extraVars = o.ansibleExtraVars && Object.keys(o.ansibleExtraVars).length > 0 ? o.ansibleExtraVars : null;
  const advanced = flags.length > 0 || !!extraVars;

  if (!o.ansibleCheck && !received && !ranWhere && !loggedIn && !advanced) return null;
  return (
    <Sheet style={{ display: "flex", flexDirection: "column", gap: 20 }}>
      {o.ansibleCheck && (
        <div style={{ color: c.text }}>
          <strong style={{ color: c.info }}>Check mode (dry run)</strong> — ansible reported what would change and{" "}
          <strong>applied nothing</strong>. The result below records the rehearsal, not a deployment.
        </div>
      )}
      {received && (
        <Section
          title="What the script received"
          collapseId="history.received"
          mark={unfilled.length > 0 ? `⚠ ${unfilled.length} required input${byCount(unfilled.length, "", "s")} unfilled` : undefined}
        >
          {/* T2.2 — the run-input audit leads: "this ran without a value someone
              said was required" is the first thing an auditor needs. */}
          {unfilled.length > 0 && (
            <div style={{ marginBottom: 8 }}>
              <div style={{ fontSize: c.fontSm, color: c.warning, background: c.warningBg, border: `1px solid ${c.warning}40`, borderRadius: c.radiusSurface, padding: "8px 10px" }}>
                ⚠ Ran with {unfilled.length} required input{byCount(unfilled.length, "", "s")} unfilled: {mono(unfilled.join(", "))}
                <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 6 }}>
                  {o.promptAcknowledged
                    ? "The operator was shown this in the Run dialog and chose to run without it."
                    : "No operator acknowledgment was recorded — this may have been triggered by a schedule, a workflow, or the API."}
                </div>
              </div>
              {o.promptAnswers && Object.keys(o.promptAnswers).length > 0 && (
                <div style={{ fontSize: c.fontSm, color: c.text, marginTop: 8 }}>
                  <span style={{ color: c.textSec }}>Supplied: </span>
                  {mono(Object.entries(o.promptAnswers).map(([k, v]) => `${k} (${v})`).join("   "))}
                </div>
              )}
            </div>
          )}
          {given.length > 0 && (
            <div style={{ marginBottom: 10 }}>
              <div style={fieldLabelStyle("0 0 4px")}>Values it was given ({given.length})</div>
              <CappedList>
                <ul aria-label="Values the run was given" style={{ listStyle: "none", margin: 0, padding: 0, display: "flex", flexDirection: "column", gap: 2 }}>
                  {given.map(([k, v]) => (
                    <li key={k} style={{ ...rowStyle(), paddingRight: 0 }}>
                      <span aria-hidden style={dot(forThisRun.has(k) ? c.warning : c.textMuted)} />
                      <span style={{ fontFamily: c.mono, color: c.text }}>{k}</span>
                      <span aria-hidden style={{ color: c.textMuted }}>=</span>
                      <span style={{ fontFamily: c.mono, color: c.textSec, overflowWrap: "anywhere" }}>{v === "" ? <em>empty</em> : v}</span>
                      <KindTag>{tagOf(k)}</KindTag>
                    </li>
                  ))}
                </ul>
              </CappedList>
              <div style={{ fontSize: c.fontXs, color: c.textMuted, marginTop: 4, maxWidth: "70ch" }}>
                Plain values, kept on the run. Stored secrets, variables and keys are listed below by name; their values are never kept on a
                run.
              </div>
            </div>
          )}
          <CappedList>
            <RunReferences refs={refs} error={refsError} />
          </CappedList>
        </Section>
      )}
      {ranWhere && (
        <Section title="Where it ran" collapseId="history.where">
          {o.scope && line("Scope, chosen for this run", mono(o.scope))}
          {(d.targetGroups?.length ?? 0) > 0 && line("Target groups, the job's own", mono(d.targetGroups!.join(", ")))}
          {(o.hosts?.length ?? 0) > 0 && line("Hosts, chosen for this run", o.hosts!.join(", "))}
          {(o.groups?.length ?? 0) > 0 && line("Groups, chosen for this run", o.groups!.join(", "))}
          {o.ansibleLimit && line("--limit", mono(o.ansibleLimit))}
        </Section>
      )}
      {/* CA — the run logged in as an identity chosen for it rather than each
          host's configured one. Label only for the key — never material. */}
      {loggedIn && (
        <Section title="How it logged in" collapseId="history.login">
          {line(
            "Chosen for this run",
            <>
              {o.sshUser && mono(o.sshUser)}
              {o.sshUser && o.sshCredential && " · "}
              {o.sshCredential && <>key {mono(o.sshCredential)}</>}
            </>,
          )}
        </Section>
      )}
      {advanced && (
        <Section title="Advanced" collapseId="history.advanced">
          {flags.length > 0 &&
            line(
              "Ansible",
              flags.map((part, i) => (
                <code key={i} style={{ fontFamily: c.mono, marginRight: 8 }}>
                  {part}
                </code>
              )),
            )}
          {extraVars && line("Extra-vars", mono(Object.entries(extraVars).map(([k, v]) => `${k}=${v}`).join("   ")))}
        </Section>
      )}
    </Sheet>
  );
}
