import { useEffect, useRef, useState, type ReactNode } from "react";
import { api, csrfHeader, errMsg } from "../api/client";
import type { components } from "../api/schema";
import { c } from "../theme";
import { Btn, Input, Modal } from "./ui";

// 2.7.1 NM — renaming a job or a workflow built in the app.
//
// The dialog asks the server what the rename would do (the rename itself, in
// a transaction it rolls back: ?dryRun=1) each time the name settles, and
// shows the answer before anything is changed: what is updated with it, what
// cannot be (files of the agency's repository that name it), and what the new
// name would pick up. It mirrors nothing: every list here is the server's.

type Report = components["schemas"]["RenameReport"];
type Ref = components["schemas"]["RenameRef"];

const NAME_RE = /^[a-z0-9][a-z0-9_-]{0,63}$/;

export function RenameDialog({
  kind,
  id,
  name,
  onClose,
  onRenamed,
}: {
  kind: "job" | "workflow";
  /** The definition's row id, as the edit routes take it. */
  id: number;
  name: string;
  onClose: () => void;
  onRenamed: (newName: string) => void;
}) {
  const [next, setNext] = useState(name);
  const [report, setReport] = useState<Report | null>(null);
  const [error, setError] = useState("");
  const [checking, setChecking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [ack, setAck] = useState(false);
  const seq = useRef(0);

  const trimmed = next.trim();
  const shapeOk = NAME_RE.test(trimmed);
  const changed = trimmed !== name;

  async function send(dryRun: boolean): Promise<{ data?: Report; error?: unknown }> {
    const body = dryRun ? { name: trimmed } : { name: trimmed, gitFilesChanged: ack };
    const query = dryRun ? { dryRun: "1" as const } : {};
    const res =
      kind === "job"
        ? await api.POST("/jobs/{jobId}/rename", { params: { path: { jobId: id }, query, header: csrfHeader }, body })
        : await api.POST("/workflows/{workflowId}/rename", {
            params: { path: { workflowId: id }, query, header: csrfHeader },
            body,
          });
    return { data: res.data as Report | undefined, error: res.error };
  }

  // Preview once the name has settled.
  useEffect(() => {
    // Bumped first, so a preview still in flight for an earlier name is
    // dropped even when this name is not asked about at all.
    const mine = ++seq.current;
    setReport(null);
    setError("");
    setAck(false);
    setChecking(false);
    if (!changed || !shapeOk) return;
    const t = setTimeout(async () => {
      setChecking(true);
      const { data, error: e } = await send(true);
      if (mine !== seq.current) return;
      setChecking(false);
      if (e) setError(errMsg(e));
      else if (data) setReport(data);
    }, 400);
    return () => clearTimeout(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [trimmed]);

  const outside = (report?.gitSteps.length ?? 0) + (report?.gitReactions.length ?? 0);
  const canRename = !!report && !busy && !checking && (outside === 0 || ack);

  async function rename() {
    setBusy(true);
    setError("");
    const { error: e } = await send(false);
    setBusy(false);
    if (e) {
      setError(errMsg(e));
      // Something changed since the preview (a sync added a file that names
      // it, a run started): ask again, so the dialog shows what is true now
      // and the tick appears when it is needed.
      if ((e as { code?: string })?.code === "git_files_named") {
        const mine = ++seq.current;
        setAck(false);
        const again = await send(true);
        if (mine === seq.current && again.data) setReport(again.data);
      }
      return;
    }
    onRenamed(trimmed);
  }

  const word = kind === "job" ? "job" : "workflow";
  return (
    <Modal
      title={`Rename ${name}`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          {error && (
            <div role="alert" style={{ color: c.danger, fontSize: c.fontSm }}>
              {error}
            </div>
          )}
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            <Btn small onClick={onClose}>
              Cancel
            </Btn>
            <Btn small primary disabled={!canRename} onClick={rename}>
              {busy ? "Renaming…" : "Rename"}
            </Btn>
          </div>
        </div>
      }
    >
      <p style={{ marginTop: 0, marginBottom: 14, fontSize: c.fontSm, color: c.textSec }}>
        The {word} stays the same {word}: its runs, notes, tags, schedules, reactions and history are kept. Its runs keep
        the name they ran under, and History shows what it is called now.
      </p>
      <label style={{ display: "block", fontSize: c.fontSm, fontWeight: 600, marginBottom: 4 }} htmlFor="rename-name">
        New name
      </label>
      <Input
        id="rename-name"
        autoFocus
        value={next}
        onChange={(e) => setNext(e.target.value)}
        style={{ width: "100%", fontFamily: c.mono }}
      />
      {changed && !shapeOk && trimmed !== "" && (
        <div style={{ color: c.danger, fontSize: c.fontXs, marginTop: 4 }}>
          Lowercase letters, digits, - and _, starting with a letter or digit, at most 64 characters.
        </div>
      )}
      {checking && <div style={{ fontSize: c.fontSm, color: c.textSec, marginTop: 12 }}>Checking…</div>}
      {report && <ReportView report={report} word={word} ack={ack} onAck={setAck} />}
    </Modal>
  );
}

function ReportView({
  report,
  word,
  ack,
  onAck,
}: {
  report: Report;
  word: string;
  ack: boolean;
  onAck: (v: boolean) => void;
}) {
  const updated: string[] = [];
  const n = (k: number, one: string, many: string) => (k === 1 ? `1 ${one}` : `${k} ${many}`);
  const wfCount = report.workflows.length + report.otherWorkflows;
  if (wfCount > 0) updated.push(n(wfCount, "workflow that runs it", "workflows that run it"));
  if (report.scheduleEntries > 0) updated.push(n(report.scheduleEntries, "schedule entry", "schedule entries"));
  if (report.reactions > 0) updated.push(n(report.reactions, "reaction of its own", "reactions of its own"));
  if (report.watching > 0) updated.push(n(report.watching, "reaction that watches it", "reactions that watch it"));
  if (report.alertRules > 0) updated.push(n(report.alertRules, "alert rule", "alert rules"));
  if (report.parkedRuns > 0) updated.push(n(report.parkedRuns, "waiting run", "waiting runs"));
  if (report.bindings > 0) updated.push(n(report.bindings, "stored reference", "stored references"));
  // A file that both runs it and watches it is listed once.
  const outside = [...report.gitSteps, ...report.gitReactions].filter(
    (f, i, all) => all.findIndex((g) => (g.path || g.name) === (f.path || f.name) && g.agencyId === f.agencyId) === i,
  );
  return (
    <div style={{ marginTop: 16, display: "flex", flexDirection: "column", gap: 14, fontSize: c.fontSm }}>
      <Part title="Updated with it">
        {updated.length === 0 ? (
          <span style={{ color: c.textSec }}>Nothing else names it.</span>
        ) : (
          <ul style={list}>
            {updated.map((u) => (
              <li key={u}>{u}</li>
            ))}
          </ul>
        )}
        {report.workflows.length > 0 && <Names refs={report.workflows} />}
        {report.otherWorkflows > 0 && (
          <div style={{ color: c.textSec, marginTop: 4 }}>
            {n(report.otherWorkflows, "workflow", "workflows")} of other agencies run it too; their steps are updated.
          </div>
        )}
      </Part>

      <Part title="Triggers">
        Service accounts calling it as <code>{report.oldName}</code> stop reaching it: from the rename such a call is
        refused, and listed on the Notices page with the caller. Point them at its new name, or at the trigger by
        identity (<code>/api/v1/trigger/{word}s/by-uid/{report.uid}</code>), which no rename changes.
      </Part>

      {outside.length > 0 && (
        <Part title="Will stop finding it" tone={c.warning}>
          These files of its agency&rsquo;s repository name it as <code>{report.oldName}</code>, and Cronomicon does not
          change files. Until each is changed, a workflow file&rsquo;s steps that run it fail, and a file whose reaction
          watches it is not synced.
          <ul style={list}>
            {outside.map((r) => (
              <li key={(r.uid ?? "") + r.name}>
                <code>{r.path || r.name}</code>
              </li>
            ))}
          </ul>
          <label style={{ display: "flex", gap: 6, alignItems: "center", marginTop: 6 }}>
            <input type="checkbox" checked={ack} onChange={(e) => onAck(e.target.checked)} />I will change these files
          </label>
        </Part>
      )}

      {(report.nameOnlySteps.length > 0 || report.unpinnedWatchers > 0 || report.takesFormerNameOf.length > 0) && (
        <Part title={`The name ${report.newName} is already looked for`} tone={c.warning}>
          <ul style={list}>
            {report.nameOnlySteps.length > 0 && (
              <li>
                {n(report.nameOnlySteps.length, "workflow has a step", "workflows have a step")} that names{" "}
                {report.newName} and will run this {word}: <Names refs={report.nameOnlySteps} inline />
              </li>
            )}
            {report.unpinnedWatchers > 0 && (
              <li>{n(report.unpinnedWatchers, "reaction watches", "reactions watch")} that name and will fire on this {word}.</li>
            )}
            {report.takesFormerNameOf.length > 0 && (
              <li>
                It was the name of <Names refs={report.takesFormerNameOf} inline /> before: a trigger still calling that
                name (refused until now) will start this {word}.
              </li>
            )}
          </ul>
        </Part>
      )}
    </div>
  );
}

export const list = { margin: "4px 0 0", paddingLeft: 18 } as const;

export function Part({ title, tone, children }: { title: string; tone?: string; children: ReactNode }) {
  return (
    <div>
      <div style={{ fontWeight: 600, marginBottom: 2, color: tone ?? c.text }}>{title}</div>
      <div>{children}</div>
    </div>
  );
}

export function Names({ refs, inline }: { refs: Ref[]; inline?: boolean }) {
  const text = refs.map((r) => r.name + (r.binned ? " (in the recycle bin)" : "")).join(", ");
  return inline ? <>{text}</> : <div style={{ color: c.textSec, marginTop: 4 }}>{text}</div>;
}
