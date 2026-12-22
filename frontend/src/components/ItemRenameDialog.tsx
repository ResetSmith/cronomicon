import { useEffect, useRef, useState } from "react";
import { api, csrfHeader, errMsg } from "../api/client";
import type { components } from "../api/schema";
import { c } from "../theme";
import { Names, Part, list } from "./RenameDialog";
import { Btn, Input, Modal } from "./ui";
import { byCount } from "../utils/words";

// 2.7.1 SR — renaming a scope built in the app or an SSH key. As the job's
// dialog, it asks the server what the rename would do (?dryRun=1, the rename
// rolled back) each time the name settles, and mirrors nothing.

type ScopeReport = components["schemas"]["ScopeRenameReport"];
type KeyReport = components["schemas"]["KeyRenameReport"];
type Row = components["schemas"]["RenameRow"];
type Binding = components["schemas"]["RenameBinding"];

// A key's label is a variable name (envref.ValidateRowName); a scope's name
// is the create form's rule (the API's LocalScopeInput).
const KEY_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;
const SCOPE_RE = /^[A-Za-z0-9_-]+$/;

export function ItemRenameDialog({
  kind,
  id,
  name,
  onClose,
  onRenamed,
}: {
  kind: "scope" | "key";
  id: string;
  name: string;
  onClose: () => void;
  onRenamed: (newName: string) => void;
}) {
  const [next, setNext] = useState(name);
  const [report, setReport] = useState<ScopeReport | KeyReport | null>(null);
  const [error, setError] = useState("");
  const [checking, setChecking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [ack, setAck] = useState(false);
  const seq = useRef(0);

  const trimmed = next.trim();
  const shapeOk = (kind === "key" ? KEY_RE : SCOPE_RE).test(trimmed);
  const changed = trimmed !== name;

  async function send(dryRun: boolean): Promise<{ data?: ScopeReport | KeyReport; error?: unknown }> {
    const body = dryRun ? { name: trimmed } : { name: trimmed, gitFilesChanged: ack };
    const query = dryRun ? { dryRun: "1" as const } : {};
    const res =
      kind === "scope"
        ? await api.POST("/scopes/{scopeId}/rename", { params: { path: { scopeId: id }, query, header: csrfHeader }, body })
        : await api.POST("/ssh/credentials/{credentialId}/rename", {
            params: { path: { credentialId: id }, query, header: csrfHeader },
            body,
          });
    return { data: res.data as ScopeReport | KeyReport | undefined, error: res.error };
  }

  useEffect(() => {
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

  // Files of agencies the caller may not read are counted, not listed; the
  // word covers them as it covers those shown.
  const outside = (report?.gitJobs.length ?? 0) + (report && "othersGitJobs" in report ? report.othersGitJobs : 0);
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
        {kind === "scope"
          ? "Its hosts, inventory, runners, tags and agency stay. What its agency holds under the old name moves with it; runs that have started keep the name they ran under."
          : "Its material, agency, runners and usage history stay. What finds this key by its label moves with it; another agency's key of the same label is left alone."}
      </p>
      <label style={{ display: "block", fontSize: c.fontSm, fontWeight: 600, marginBottom: 4 }} htmlFor="rename-item-name">
        {kind === "scope" ? "New name" : "New label"}
      </label>
      <Input
        id="rename-item-name"
        autoFocus
        value={next}
        onChange={(e) => setNext(e.target.value)}
        style={{ width: "100%", fontFamily: c.mono }}
      />
      {changed && !shapeOk && trimmed !== "" && (
        <div style={{ color: c.danger, fontSize: c.fontXs, marginTop: 4 }}>
          {kind === "key"
            ? "Letters, digits and _, not starting with a digit: the label is part of a variable name."
            : "Letters, digits, - and _ only."}
        </div>
      )}
      {checking && <div style={{ fontSize: c.fontSm, color: c.textSec, marginTop: 12 }}>Checking…</div>}
      {report && kind === "scope" && <ScopeView r={report as ScopeReport} ack={ack} onAck={setAck} />}
      {report && kind === "key" && <KeyView r={report as KeyReport} ack={ack} onAck={setAck} />}
    </Modal>
  );
}

const n = (k: number, one: string, many: string) => (k === 1 ? `1 ${one}` : `${k} ${many}`);
const rowWord = (r: Row) => (r.kind === "secret" ? "secret" : "variable");

function Moved({ items }: { items: string[] }) {
  return items.length === 0 ? (
    <span style={{ color: c.textSec }}>Nothing else names it.</span>
  ) : (
    <ul style={list}>
      {items.map((u) => (
        <li key={u}>{u}</li>
      ))}
    </ul>
  );
}

function Ack({
  files,
  hidden = 0,
  old,
  ack,
  onAck,
  what,
}: {
  files: { name: string; path?: string; uid?: string }[];
  hidden?: number;
  old: string;
  ack: boolean;
  onAck: (v: boolean) => void;
  what: string;
}) {
  return (
    <Part title="Will stop finding it" tone={c.warning}>
      These job files of a repository {what} <code>{old}</code>, and Cronomicon does not change files. Until each is
      changed, its runs fail.
      <ul style={list}>
        {files.map((r) => (
          <li key={(r.uid ?? "") + r.name}>
            <code>{r.path || r.name}</code>
          </li>
        ))}
        {hidden > 0 && (
          <li style={{ color: c.textSec }}>
            {n(hidden, "file", "files")} in the repository of an agency you cannot see; ask its administrators to
            change {byCount(hidden, "it", "them")}.
          </li>
        )}
      </ul>
      <label style={{ display: "flex", gap: 6, alignItems: "center", marginTop: 6 }}>
        <input type="checkbox" checked={ack} onChange={(e) => onAck(e.target.checked)} />I will change these files
      </label>
    </Part>
  );
}

function ScopeView({ r, ack, onAck }: { r: ScopeReport; ack: boolean; onAck: (v: boolean) => void }) {
  const moved: string[] = [];
  if (r.jobs.length > 0) moved.push(n(r.jobs.length, "job", "jobs"));
  const secrets = r.rows.filter((x) => x.kind === "secret").length;
  const vars = r.rows.length - secrets;
  if (vars > 0) moved.push(n(vars, "variable", "variables"));
  if (secrets > 0) moved.push(n(secrets, "secret", "secrets"));
  if (r.waitingRuns > 0) moved.push(n(r.waitingRuns, "waiting run", "waiting runs"));
  if (r.deferredRuns > 0) moved.push(n(r.deferredRuns, "deferred run", "deferred runs"));
  if (r.revisions > 0) moved.push(n(r.revisions, "saved version of its jobs", "saved versions of its jobs"));
  const already = r.alreadyJobs.length + r.alreadyRows.length + r.alreadyRuns;
  return (
    <div style={{ marginTop: 16, display: "flex", flexDirection: "column", gap: 14, fontSize: c.fontSm }}>
      <Part title="Updated with it">
        <Moved items={moved} />
        {r.jobs.length > 0 && <Names refs={r.jobs} />}
      </Part>
      {r.gitJobs.length > 0 && <Ack files={r.gitJobs} old={r.oldName} ack={ack} onAck={onAck} what="name the scope" />}
      {r.stopReaching.length > 0 && (
        <Part title="Stays on the old name" tone={c.warning}>
          These belong to another agency and are shared into this one; other scopes named <code>{r.oldName}</code> use
          them, so they are not moved, and this scope&rsquo;s runs no longer receive them:{" "}
          {r.stopReaching.map((x) => `${x.key} (${rowWord(x)})`).join(", ")}.
        </Part>
      )}
      {r.localInventory.length > 0 && (
        <Part title="Runners on their own inventory">
          Their inventory files name scopes and are not changed. If one lists <code>{r.oldName}</code>, rename it there:{" "}
          {r.localInventory.map((x) => x.name).join(", ")}.
        </Part>
      )}
      {already > 0 && (
        <Part title={`The name ${r.newName} is already used`} tone={c.warning}>
          <ul style={list}>
            {r.alreadyJobs.length > 0 && (
              <li>
                {n(r.alreadyJobs.length, "job names", "jobs name")} it and will run on this scope: <Names refs={r.alreadyJobs} inline />
              </li>
            )}
            {r.alreadyRows.length > 0 && (
              <li>
                {r.alreadyRows.map((x) => `${x.key} (${rowWord(x)})`).join(", ")} {byCount(r.alreadyRows.length, "is", "are")} set on
                it and will reach this scope&rsquo;s runs.
              </li>
            )}
            {r.alreadyRuns > 0 && <li>{n(r.alreadyRuns, "waiting run names", "waiting runs name")} it.</li>}
          </ul>
        </Part>
      )}
    </div>
  );
}

function KeyView({ r, ack, onAck }: { r: KeyReport; ack: boolean; onAck: (v: boolean) => void }) {
  const moved: string[] = [];
  if (r.bindings.length > 0) moved.push(n(r.bindings.length, "key file of a job or script", "key files of jobs and scripts"));
  if (r.loginJobs.length > 0) moved.push(n(r.loginJobs.length, "job that logs in with it", "jobs that log in with it"));
  if (r.waitingRuns > 0) moved.push(n(r.waitingRuns, "waiting run", "waiting runs"));
  if (r.deferredRuns > 0) moved.push(n(r.deferredRuns, "deferred run", "deferred runs"));
  if (r.hostRecords.length > 0) moved.push(n(r.hostRecords.length, "host record", "host records"));
  if (r.revisions > 0) moved.push(n(r.revisions, "saved version of a job", "saved versions of jobs"));
  const kept = r.bindings.filter((b: Binding) => b.as === r.oldName).length;
  const already = r.alreadyBindings.length + r.alreadyJobs.length + r.alreadyRuns;
  return (
    <div style={{ marginTop: 16, display: "flex", flexDirection: "column", gap: 14, fontSize: c.fontSm }}>
      <Part title="Updated with it">
        <Moved items={moved} />
        {r.others > 0 && (
          <div style={{ color: c.textSec, marginTop: 4 }}>
            And {n(r.others, "more", "more")} in agencies you cannot see, not shown.
          </div>
        )}
      </Part>
      {kept > 0 && (
        <Part title="Scripts keep reading the old name">
          {n(kept, "key file is", "key files are")} given the variable name <code>CRONOMICON_KEY_{r.oldName}</code>, so
          the scripts that read it need no change. Rename the variable on the job when you change the script.
        </Part>
      )}
      {(r.gitJobs.length > 0 || r.othersGitJobs > 0) && (
        <Ack files={r.gitJobs} hidden={r.othersGitJobs} old={r.oldName} ack={ack} onAck={onAck} what="log in with" />
      )}
      {r.inventories.length > 0 && (
        <Part title="Inventories that name it">
          Their text is not changed; change <code>{r.oldName}</code> there: {r.inventories.map((x) => x.name).join(", ")}.
        </Part>
      )}
      {r.othersUnchanged > 0 && (
        <div style={{ color: c.textSec }}>
          {n(r.othersUnchanged, "inventory or reference", "inventories or references")} in agencies you cannot see name
          the old or the new label; they are not changed.
        </div>
      )}
      {already > 0 && (
        <Part title={`The label ${r.newName} is already looked for`} tone={c.warning}>
          <ul style={list}>
            {r.alreadyBindings.length > 0 && (
              <li>
                {n(r.alreadyBindings.length, "key file names", "key files name")} it and will receive this key:{" "}
                {r.alreadyBindings.map((b) => b.ownerName).join(", ")}
              </li>
            )}
            {r.alreadyJobs.length > 0 && (
              <li>
                {n(r.alreadyJobs.length, "job logs", "jobs log")} in with it and will use this key: <Names refs={r.alreadyJobs} inline />
              </li>
            )}
            {r.alreadyRuns > 0 && <li>{n(r.alreadyRuns, "waiting run names", "waiting runs name")} it.</li>}
          </ul>
        </Part>
      )}
    </div>
  );
}
