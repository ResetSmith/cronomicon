import { useEffect, useMemo, type ReactNode } from "react";
import { api } from "../../api/client";
import { useGet } from "../../hooks";
import { c } from "../../theme";
import { CappedList, InlineLoading, SubLabel } from "../../components/ui";
import { JobKeyField, KEY_NEEDS_AGENT, ReferenceRow, refKey, useReferenceValidation } from "../../components/ReferenceBindings";
import { KindTag, ScheduleValueRow, dot, refKindTag, replacedByNote, rowStyle, type ScheduleValue } from "../../components/receivesParts";
import { isRunnerOnly } from "../../runtypes";
import type { components } from "../../api/schema";
import { byCount } from "../../utils/words";

// The job's expanded panel: "What the script receives" (2.7.0), read-only, as
// the composer's part of that name and the Run dialog's section list it. It
// replaces the panel's "Secrets & variables" section (JobEffectiveReferences,
// JP-4b), and adds what the panel never showed: the job's fixed values and the
// names it takes from the runner's environment. The run inputs (JobPrompts)
// are passed in and drawn as the list's first block, inside unchanged.
//
// What dispatch hands a run is the union of the job's and its script's
// declared references (collectRunBindings): read here as JobEffectiveReferences
// read it, deduped by kind, name and alias, the job's own winning a tie.
//
// Key files (decision 2 of .aidata/20261216-2.7.0-vocabulary-alignment.md): a
// job built in the app edits them in the composer, so here they are rows like
// the rest. A job from Git has no other in-app home for them (a file does not
// state its bindings; they are app data on it), so it keeps the key editor
// (JobKeyField) here.

type ReferenceBinding = components["schemas"]["ReferenceBinding"];
type Job = components["schemas"]["Job"];


/** The required inputs of a SCHEDULED job that nothing answers when a schedule
 *  fires (no default, no non-empty fixed value, no schedule value): every
 *  scheduled run records them as unfilled. The panel's warning and its folded
 *  mark both read this. */
export function unschedulableInputs(job: Pick<Job, "prompts" | "env" | "schedules" | "schedule">): string[] {
  const scheduled = (job.schedules ?? []).length > 0 || !!job.schedule;
  if (!scheduled) return [];
  const jobEnvKeys = new Set(
    Object.entries(job.env ?? {})
      .filter(([, v]) => (v ?? "").trim() !== "")
      .map(([k]) => k),
  );
  const scheduleEnvKeys = new Set((job.schedules ?? []).flatMap((s) => Object.keys(s.env ?? {})));
  return (job.prompts ?? [])
    .filter((p) => p.required && !!p.name && (p.default ?? "").trim() === "" && !jobEnvKeys.has(p.name) && !scheduleEnvKeys.has(p.name))
    .map((p) => p.name as string);
}

export function JobReceives({
  job,
  jobId,
  inputs,
  loaded,
  onCount,
  onProblems,
}: {
  job: Job;
  jobId: number;
  inputs: ReactNode;
  loaded: boolean;
  /** How many things the runs receive (inputs, references, fixed values, runner names), for the section's heading; null while loading. */
  onCount?: (n: number | null) => void;
  /** 2.7.0: what a folded section's mark says (references that will not resolve, inputs no schedule
   *  can answer, key files a shell run cannot take on the local runner); null when nothing needs a look. */
  onProblems?: (mark: string | null) => void;
}) {
  const fromGit = job.source === "git";
  const jobQ = useGet<{ bindings?: ReferenceBinding[] }>(
    () => api.GET("/job-reference-bindings/{jobId}", { params: { path: { jobId } } }),
    [jobId],
  );
  const scriptRef = job.scriptRef ?? "";
  const scriptQ = useGet<{ bindings?: ReferenceBinding[] }>(
    () =>
      scriptRef
        ? api.GET("/script-reference-bindings/{name}", { params: { path: { name: scriptRef } } })
        : Promise.resolve({ data: { bindings: [] } }),
    [scriptRef],
  );
  const effective = useMemo(() => {
    const out: { b: ReferenceBinding; fromScript: boolean }[] = [];
    const seen = new Set<string>();
    const k = (b: ReferenceBinding) => `${b.kind}\u0001${b.name}\u0001${b.as ?? ""}`;
    for (const b of jobQ.data?.bindings ?? []) {
      // A Git job's own keys are the editor's, below the list.
      if (fromGit && b.kind === "key") continue;
      if (seen.has(k(b))) continue;
      seen.add(k(b));
      out.push({ b, fromScript: false });
    }
    for (const b of scriptQ.data?.bindings ?? []) {
      if (seen.has(k(b))) continue;
      seen.add(k(b));
      out.push({ b, fromScript: true });
    }
    return out;
  }, [jobQ.data, scriptQ.data, fromGit]);
  const refs = useMemo(() => effective.map((e) => e.b), [effective]);
  const { byKey } = useReferenceValidation(refs, job.scope ?? "", true);
  const vk = refKey;

  const ready = loaded && !jobQ.loading && !scriptQ.loading;
  // A list that could not be read is not an empty one: it is said, never counted.
  const unread = [
    jobQ.error && !jobQ.data ? `the job declares: ${jobQ.error}` : "",
    scriptQ.error && !scriptQ.data ? `its script ${scriptRef} declares: ${scriptQ.error}` : "",
  ].filter(Boolean);
  const fixed = Object.entries(job.env ?? {});
  const scheduleValues: ScheduleValue[] = (job.schedules ?? []).flatMap((s) =>
    Object.entries(s.env ?? {}).map(([name, value]) => ({ schedule: s.sourceRef || s.name || "", name, value })),
  );
  const fixedNames = fixed.map(([k]) => k);
  const passthrough = isRunnerOnly(job.type) ? (job.envPassthrough ?? []) : [];
  // A Git job's own key files are the editor's below, and are received like the rest.
  const ownKeys = fromGit ? (jobQ.data?.bindings ?? []).filter((b) => b.kind === "key").length : 0;
  const count = ready && unread.length === 0 ? ownKeys + (job.prompts ?? []).length + effective.length + fixed.length + scheduleValues.length + passthrough.length : null;
  useEffect(() => {
    onCount?.(count);
  }, [count, onCount]);
  const unresolved = refs.filter((b) => byKey[vk(b)] && !byKey[vk(b)].ok).length;
  const unanswered = unschedulableInputs(job).length;
  const keysNeedAgent = !fromGit && effective.some((e) => e.b.kind === "key" && !e.fromScript) && !isRunnerOnly(job.type);
  const mark = [
    ready && unread.length > 0 ? "could not all be read" : "",
    unresolved ? `${unresolved} will not resolve` : "",
    unanswered ? `${unanswered} input${byCount(unanswered, "", "s")} no schedule can answer` : "",
    keysNeedAgent ? "key files need an agent" : "",
  ]
    .filter(Boolean)
    .join(" · ");
  useEffect(() => {
    onProblems?.(mark ? `⚠ ${mark}` : null);
  }, [mark, onProblems]);

  if (!ready) return <InlineLoading what="what this job's runs receive" />;

  const appKeys = !fromGit && effective.some((e) => e.b.kind === "key" && !e.fromScript);
  const nothing = !inputs && effective.length === 0 && fixed.length === 0 && scheduleValues.length === 0 && passthrough.length === 0 && !fromGit && unread.length === 0;

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
      {unread.map((u) => (
        <div key={u} style={{ fontSize: c.fontSm, color: c.danger, overflowWrap: "anywhere" }}>Could not read what {u}</div>
      ))}
      {nothing && (
        <div style={{ fontSize: c.fontSm, color: c.textMuted }}>Nothing declared: this job&rsquo;s runs receive nothing from it.</div>
      )}
      {inputs && (
        <div>
          <SubLabel>Asked at run time</SubLabel>
          {inputs}
        </div>
      )}
      {(effective.length > 0 || fixed.length > 0 || scheduleValues.length > 0 || passthrough.length > 0) && (
        // 2.7.0: past about ten rows the list scrolls (LIST_MAX_H); the
        // inputs above keep their own five-row cap, a separate block.
        <CappedList>
        <ul aria-label="What this job's runs receive" style={{ listStyle: "none", margin: 0, padding: 0, display: "flex", flexDirection: "column", gap: 2 }}>
          {effective.map(({ b, fromScript }) => (
            <ReferenceRow
              key={`${fromScript ? "s" : "j"}${vk(b)}`}
              b={b}
              v={byKey[vk(b)]}
              quiet
              trailing={
                <>
                  {refKindTag(b.kind)}
                  {fromScript && (
                    <span title={`Declared on ${scriptRef}: every job using that script receives it.`} style={{ fontSize: c.fontXs, color: c.textMuted }}>
                      from the script
                    </span>
                  )}
                </>
              }
            />
          ))}
          {fixed.map(([k, v]) => (
            <li key={`f${k}`} style={{ ...rowStyle(), paddingRight: 0 }}>
              <span aria-hidden style={dot(c.textMuted)} />
              <span style={{ fontFamily: c.mono, color: c.text }}>{k}</span>
              <span aria-hidden style={{ color: c.textMuted }}>=</span>
              <span style={{ fontFamily: c.mono, color: c.textSec, overflowWrap: "anywhere" }}>{v === "" ? <em>empty</em> : v}</span>
              <KindTag title="The job's own value, the same on every run. Plaintext: visible in the job and in run logs.">Fixed value</KindTag>
              {replacedByNote(k, scheduleValues)}
            </li>
          ))}
          {scheduleValues.map((v, i) => (
            <ScheduleValueRow key={`sv${i}:${v.schedule}:${v.name}`} v={v} fixedNames={fixedNames} />
          ))}
          {passthrough.map((n) => (
            <li key={`t${n}`} style={{ ...rowStyle(), paddingRight: 0 }}>
              <span aria-hidden style={dot(c.textSec)} />
              <span style={{ fontFamily: c.mono, color: c.text }}>{n}</span>
              <KindTag title="Read by the runner from its own environment and passed to the run. The value never leaves the runner.">
                From the runner&rsquo;s environment
              </KindTag>
            </li>
          ))}
        </ul>
        </CappedList>
      )}
      {appKeys && !isRunnerOnly(job.type) && (
        <div style={{ fontSize: c.fontXs, color: c.warning, maxWidth: "70ch" }}>{KEY_NEEDS_AGENT}</div>
      )}
      {fromGit && !(jobQ.error && !jobQ.data) && <JobKeyField jobId={jobId} scope={job.scope ?? ""} runType={job.type} onChanged={jobQ.refetch} />}
    </div>
  );
}
