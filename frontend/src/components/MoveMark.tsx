import { useCallback, useEffect, useState } from "react";
import { api, errMsg } from "../api/client";
import type { components } from "../api/schema";
import { c } from "../theme";
import { byCount } from "../utils/words";
import { DownloadFilesButton, type DownloadTarget } from "./DownloadFiles";
import { type DefinitionKind, useAgencyWord } from "./ManagedInGit";
import { AlertBanner, Btn, InlineLoading, Modal } from "./ui";
import { fmtStampFull } from "../utils/datetime";

// A definition changes owner and stays itself (2.6.1, HO; the screens are HO5).
//
// A job, a workflow or a schedule built in the app is HANDED OVER to its
// agency's repository: a composer marks it here, downloads its files, commits
// them and syncs; the sync that finds the file takes the row over, keeping its
// identity (its runs, tags, notes, bindings and pause). One managed in Git is
// KEPT IN THE APP when its file is removed (the return): a composer marks it
// here, then removes the file; the sync that finds it gone keeps it, built in
// the app, where it would delete it.
//
// One component for the mark's state, its button and its dialog, used by the
// three panels (MovePanel) and, for what an editor must say, the three editors
// (MoveEditorNote). It reads GET /moves/{kind}/{uid} when it is shown, never
// per list row: for a Git definition the read runs the editor's checks. Who
// may mark (canMark) and whether the definition may be marked (handover.allowed,
// return.allowed) are the server's answers; a refusal disables the button with
// the server's reason (FX-7).

type MoveView = components["schemas"]["DefinitionMove"];
type MoveRef = components["schemas"]["DefinitionMoveRef"];

/** The definition's move, read again when refreshKey changes (a save in the
 *  editor, a list row whose source changed under an open panel). An answer
 *  for another definition, or one overtaken by a later read, is dropped. */
export function useMove(kind: DefinitionKind, uid: string | null | undefined, refreshKey?: unknown, followOthers = false) {
  const [data, setData] = useState<MoveView | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [tick, setTick] = useState(0);
  useEffect(() => {
    setData(null);
    setError(null);
  }, [kind, uid]);
  useEffect(() => {
    if (!uid) return;
    let current = true;
    setLoading(true);
    void (async () => {
      const { data: d, error: e } = await api.GET("/moves/{kind}/{uid}", { params: { path: { kind, uid } } });
      if (!current) return;
      setLoading(false);
      if (e || !d) {
        setError(e ? errMsg(e) : "the definition's move could not be read");
        return;
      }
      setError(null);
      setData(d);
    })();
    return () => {
      current = false;
    };
  }, [kind, uid, refreshKey, tick]);
  // followOthers: the panel's MovePanel changed the mark, and this reader is
  // another (Rename… on the same panel): read it again. The MovePanel itself
  // takes the PUT's answer and is not asked to read twice.
  useEffect(() => {
    if (!followOthers) return;
    const onChanged = (e: Event) => {
      const d = (e as CustomEvent<{ kind: string; uid: string }>).detail;
      if (d && d.kind === kind && d.uid === uid) setTick((n) => n + 1);
    };
    window.addEventListener(MOVE_CHANGED, onChanged);
    return () => window.removeEventListener(MOVE_CHANGED, onChanged);
  }, [kind, uid, followOthers]);
  const reload = useCallback(() => setTick((n) => n + 1), []);
  return { data, setData, error, loading, reload };
}

const MOVE_CHANGED = "cronomicon:move-changed";

/** Tells every useMove of the definition that its mark changed. */
function announceMoveChanged(kind: string, uid: string) {
  window.dispatchEvent(new CustomEvent(MOVE_CHANGED, { detail: { kind, uid } }));
}

/** A request's error in words, or that there was no answer at all. */
function why(e: unknown): string {
  return e ? errMsg(e) : "the server gave no answer";
}

async function putMark(kind: string, uid: string, direction: "handover" | "return") {
  const res = await api.PUT("/moves/{kind}/{uid}", {
    params: { path: { kind: kind as DefinitionKind, uid } },
    body: { direction },
  });
  if (!res.error) announceMoveChanged(kind, uid);
  return res;
}

const noteStyle = () => ({ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6, maxWidth: 720 }) as const;

function MarkedBy({ mark }: { mark: NonNullable<MoveView["mark"]> }) {
  return (
    <>
      {" "}
      (by {mark.markedBy}, {fmtStampFull(mark.markedAt)})
    </>
  );
}

function StatedByList({ items, sentence }: { items: MoveRef[]; sentence: string }) {
  if (!items.length) return null;
  return (
    <div style={noteStyle()}>
      {sentence}
      <ul style={{ margin: "4px 0 0 18px", padding: 0 }}>
        {items.map((s) => (
          <li key={`${s.kind}:${s.name}:${s.what}`}>
            the {s.kind} {s.name}: {s.what}
          </li>
        ))}
      </ul>
    </div>
  );
}

/** What a definition kept in the app has to check, until it is saved in its editor. */
function ToCheck({ items, inEditor }: { items: string[]; inEditor?: boolean }) {
  if (!items.length) return null;
  return (
    <AlertBanner type="warning">
      Kept in the app when its file was removed from the repository, with something the editor was not asked about:
      <ul style={{ margin: "4px 0 0 18px", padding: 0 }}>
        {items.map((t) => (
          <li key={t}>{t}</li>
        ))}
      </ul>
      {inEditor
        ? "Saving it here runs every check the editor has, and clears this."
        : "Open it in its editor and save it: the save runs every check the editor has, and clears this."}
    </AlertBanner>
  );
}

/** The mark's state and its button, on a job's, workflow's or schedule's panel. */
export function MovePanel({
  kind,
  uid,
  name,
  source,
  download,
  onState,
}: {
  kind: DefinitionKind;
  uid: string | null | undefined;
  name: string;
  /** The list row's source: when a sync moves the definition while the panel
   *  is open, the row's source changes and the move is read again. */
  source?: string | null;
  /** What Download files fetches, offered in the handover dialog. */
  download?: DownloadTarget;
  /** What the heading says while this is folded away: a mark, or things to check. */
  onState?: (state: string | null) => void;
}) {
  const { data, setData, error, loading, reload } = useMove(kind, uid, source);
  const checks = data?.toCheck?.length ?? 0;
  const state = error
    ? "⚠ its move could not be read"
    : checks
      ? `⚠ ${checks} ${byCount(checks, "thing", "things")} to check`
      : data?.mark
        ? data.mark.direction === "handover"
          ? "Marked to be handed over"
          : "Marked to be kept in the app"
        : null;
  useEffect(() => onState?.(state), [state, onState]);
  const [dialog, setDialog] = useState<"handover" | "return" | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const agencyWord = useAgencyWord(data?.agencyId);
  const repoWord = agencyWord ? `${agencyWord}'s repository` : "its agency's repository";
  if (!uid) return null;
  if (loading && !data) return <InlineLoading what="the definition's move" />;
  if (error) return <div style={noteStyle()}>Its move could not be read: {error}</div>;
  if (!data) return null;

  const withdraw = async () => {
    setBusy(true);
    setErr(null);
    const { error: e } = await api.DELETE("/moves/{kind}/{uid}", { params: { path: { kind, uid } } });
    setBusy(false);
    if (e) {
      setErr(errMsg(e));
      return;
    }
    // Read again: what it uses may have been marked with it since the read
    // the panel holds (the review of HO5).
    reload();
    announceMoveChanged(kind, uid);
  };
  const mark = data.mark;
  const builtInApp = data.source === "cronomicon";

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
      <ToCheck items={data.toCheck ?? []} />
      {builtInApp && mark?.direction === "handover" && (
        <div role="note" style={noteStyle()}>
          <strong>Marked to be handed over</strong> to {repoWord}
          <MarkedBy mark={mark} />: the sync that finds its file there takes it over and it keeps its identity (its runs,
          tags, notes, bindings and pause). Until then it stays built in the app. If its file was downloaded already,
          download it again after any edit here (Download the handover's files, below) and commit that one, or the file in
          the repository will replace the edit. Withdrawing this
          mark leaves the marks of what it uses: withdraw those on their own panels.
        </div>
      )}
      {!builtInApp && mark?.direction === "return" && (
        <div role="note" style={noteStyle()}>
          <strong>Marked to be kept in the app</strong> when its file is removed
          <MarkedBy mark={mark} />. Remove its file from {repoWord} and sync: the sync that finds it gone keeps it, built in
          the app, with its identity, instead of deleting it. If the file changes before it is removed, it still moves, and
          the sync says what to check.
        </div>
      )}
      <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
        {/* A marked definition's handover files stay one click away: an edit
            after the first download needs a fresh one (found writing the
            manuals for 2.6.1; the dialog was the only place to take them). */}
        {builtInApp && mark?.direction === "handover" && download && (
          <DownloadFilesButton {...download} handover label="Download the handover's files" />
        )}
        {mark ? (
          data.canMark ? (
            <Btn small disabled={busy} onClick={() => void withdraw()}>
              {busy ? "Working…" : mark.direction === "handover" ? "Withdraw the handover" : "Withdraw: keep it in Git"}
            </Btn>
          ) : (
            <MoveButton
              label={mark.direction === "handover" ? "Withdraw the handover" : "Withdraw: keep it in Git"}
              refusal="Withdrawing the mark needs Create jobs & workflows on its agency, as deleting it would"
              onClick={() => undefined}
            />
          )
        ) : builtInApp ? (
          <MoveButton
            label="Hand over to its repository…"
            refusal={!data.canMark ? "Marking it needs Create jobs & workflows on its agency, as deleting it would" : data.handover?.refusal?.message}
            onClick={() => setDialog("handover")}
          />
        ) : (
          <MoveButton
            label="Keep in the app when its file is removed…"
            refusal={data.return?.refusal?.message}
            onClick={() => setDialog("return")}
          />
        )}
        {err && (
          <span role="alert" style={{ fontSize: c.fontSm, color: c.danger }}>
            {err}
          </span>
        )}
      </div>
      {dialog === "handover" && (
        <HandoverDialog view={data} name={name} repoWord={repoWord} download={download} onDone={setData} onClose={() => setDialog(null)} />
      )}
      {dialog === "return" && (
        <ReturnDialog view={data} name={name} repoWord={repoWord} onDone={setData} onClose={() => setDialog(null)} />
      )}
    </div>
  );
}

function MoveButton({ label, refusal, onClick }: { label: string; refusal?: string | null; onClick: () => void }) {
  if (refusal) {
    return (
      <>
        <Btn small disabled title={refusal}>
          {label}
        </Btn>
        <span role="note" style={{ fontSize: c.fontSm, color: c.textMuted }}>
          {refusal}
        </span>
      </>
    );
  }
  return (
    <Btn small onClick={onClick}>
      {label}
    </Btn>
  );
}

type MarkResult = { kind: string; name: string; ok: boolean; message?: string };

function HandoverDialog({
  view,
  name,
  repoWord,
  download,
  onDone,
  onClose,
}: {
  view: MoveView;
  name: string;
  repoWord: string;
  download?: DownloadTarget;
  onDone: (v: MoveView) => void;
  onClose: () => void;
}) {
  const uses = view.handover?.uses ?? [];
  const [ticked, setTicked] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(uses.map((u) => [`${u.kind}:${u.uid}`, true])),
  );
  const [busy, setBusy] = useState(false);
  const [results, setResults] = useState<MarkResult[] | null>(null);
  const unticked = uses.filter((u) => !u.marked && !ticked[`${u.kind}:${u.uid}`]);

  const markAll = async () => {
    setBusy(true);
    const out: MarkResult[] = [];
    // The definition itself first: its answer is the panel's new state. Each
    // of what it uses is marked on its own (HO-8), and may be refused on its
    // own: the results say which.
    const self = await putMark(view.kind, view.uid, "handover");
    if (self.error || !self.data) {
      // The definition itself refused: nothing it uses is marked for a
      // handover that is not happening (the review of HO5).
      out.push({ kind: view.kind, name, ok: false, message: why(self.error) });
      setResults(out);
      setBusy(false);
      return;
    }
    out.push({ kind: view.kind, name, ok: true });
    onDone(self.data);
    for (const u of uses) {
      if (u.marked || !ticked[`${u.kind}:${u.uid}`] || !u.uid) continue;
      const r = await putMark(u.kind, u.uid, "handover");
      out.push(r.error || !r.data ? { kind: u.kind, name: u.name, ok: false, message: why(r.error) } : { kind: u.kind, name: u.name, ok: true });
    }
    setResults(out);
    setBusy(false);
  };
  const failed = results?.filter((r) => !r.ok) ?? [];
  const selfMarked = !!results?.[0]?.ok;

  return (
    <Modal
      title={`Hand over the ${view.kind} ${name}`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          {results ? (
            <>
              {download && selfMarked && <DownloadFilesButton {...download} handover />}
              <Btn small onClick={onClose}>Close</Btn>
            </>
          ) : (
            <>
              <Btn small onClick={onClose}>Cancel</Btn>
              <Btn small primary disabled={busy} onClick={() => void markAll()}>
                {busy ? "Marking…" : "Mark to hand over"}
              </Btn>
            </>
          )}
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 12, fontSize: c.fontSm, lineHeight: 1.6 }}>
        <div>
          A definition handed over keeps its identity: its runs, tags, notes, bindings and pause. Mark it, download its
          files, commit them to {repoWord} and sync. The sync that finds its file takes it over; from then the file is the
          truth, and it is changed in Git. What the app holds at that moment is kept as its last revision.
        </div>
        {uses.length > 0 && (
          <div>
            <div style={{ fontWeight: 600, marginBottom: 4 }}>What it uses that is built in the app</div>
            <div style={{ color: c.textSec }}>Each ticked one is marked too, and handed over on its own when its file is synced.</div>
            <ul style={{ listStyle: "none", margin: "6px 0 0", padding: 0 }}>
              {uses.map((u) => {
                const key = `${u.kind}:${u.uid}`;
                return (
                  <li key={key}>
                    <label style={{ display: "flex", gap: 8, alignItems: "center" }}>
                      <input
                        type="checkbox"
                        checked={u.marked || !!ticked[key]}
                        disabled={u.marked || !!results}
                        onChange={(e) => setTicked({ ...ticked, [key]: e.target.checked })}
                      />
                      the {u.kind} {u.name}
                      {u.marked && <span style={{ color: c.textMuted }}>(marked already)</span>}
                    </label>
                  </li>
                );
              })}
            </ul>
            {unticked.length > 0 && (
              <div role="note" style={{ color: c.textSec, marginTop: 6 }}>
                Unticked, {unticked.map((u) => `the ${u.kind} ${u.name}`).join(", ")} stay built in the app, and the
                repository's file will refer to a definition the repository does not hold (its sync says so).
              </div>
            )}
          </div>
        )}
        <div style={{ color: c.textSec }}>
          The download holds the files of the definitions marked to go, and nothing else: commit them all. What stays
          built in the app is named in its README, not included.
        </div>
        <StatedByList
          items={view.handover?.statedBy ?? []}
          sentence="These files of the repository say it is built in the app, which the handover makes false: change them in the same commit."
        />
        {view.handover?.callers && <div style={{ color: c.textSec }}>{view.handover.callers}</div>}
        {results && (
          <div role="status">
            {failed.length === 0 ? (
              <AlertBanner type="success">
                Marked. Download the files, commit them to {repoWord}, and sync.
              </AlertBanner>
            ) : (
              <AlertBanner type={failed.length === results.length ? "danger" : "warning"}>
                {failed.length === results.length ? "Nothing was marked." : "Marked in part."}
                <ul style={{ margin: "4px 0 0 18px", padding: 0 }}>
                  {results.map((r) => (
                    <li key={`${r.kind}:${r.name}`}>
                      the {r.kind} {r.name}: {r.ok ? "marked" : `not marked: ${r.message}`}
                    </li>
                  ))}
                </ul>
              </AlertBanner>
            )}
          </div>
        )}
      </div>
    </Modal>
  );
}

function ReturnDialog({
  view,
  name,
  repoWord,
  onDone,
  onClose,
}: {
  view: MoveView;
  name: string;
  repoWord: string;
  onDone: (v: MoveView) => void;
  onClose: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const mark = async () => {
    setBusy(true);
    setErr(null);
    const { data, error } = await putMark(view.kind, view.uid, "return");
    setBusy(false);
    if (error || !data) {
      setErr(why(error));
      return;
    }
    onDone(data);
    onClose();
  };
  return (
    <Modal
      title={`Keep the ${view.kind} ${name} in the app`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          {err && (
            <span role="alert" style={{ color: c.danger, fontSize: c.fontSm }}>
              {err}
            </span>
          )}
          <Btn small onClick={onClose}>Cancel</Btn>
          <Btn small primary disabled={busy} onClick={() => void mark()}>
            {busy ? "Marking…" : "Mark to keep in the app"}
          </Btn>
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 12, fontSize: c.fontSm, lineHeight: 1.6 }}>
        <div>
          Marked, nothing changes while its file is in {repoWord}. Then remove the file and sync: the sync that finds it
          gone keeps it, built in the app, with its identity (its runs, tags, notes, bindings and pause), instead of
          deleting it. Its last file becomes its latest revision, and from then it is changed in the app's editor.
        </div>
        <div>
          The app's editor accepts it as its file says it now. If the file changes before it is removed, it still moves,
          and the sync says what to check.
        </div>
        <div>
          <strong>To undo a handover, do this</strong>, not a revert of the commit that added the file: a revert removes
          the file, and a definition managed in Git whose file goes without this mark is deleted.
        </div>
        <StatedByList
          items={view.return?.statedBy ?? []}
          sentence="These files of the repository say it is the repository's, which the move makes false: change them in the commit that removes its file (a reaction that says onSource: git is refused at that sync, and the move waits for it)."
        />
        {view.return?.callers && <div style={{ color: c.textSec }}>{view.return.callers}</div>}
      </div>
    </Modal>
  );
}

/** What an editor says of the definition it edits: that it is marked to be
 *  handed over (an edit after the download is replaced by the file), or what
 *  it has to check since a return. Nothing otherwise. */
export function MoveEditorNote({
  kind,
  uid,
  refreshKey,
}: {
  kind: DefinitionKind;
  uid: string | null | undefined;
  /** Changed by the editor after a save, which clears what it had to check. */
  refreshKey?: unknown;
}) {
  const { data } = useMove(kind, uid, refreshKey);
  if (!data || data.source !== "cronomicon") return null;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 8, marginBottom: 12 }}>
      <ToCheck items={data.toCheck ?? []} inEditor />
      {data.mark?.direction === "handover" && (
        <AlertBanner type="info">
          This {kind} is marked to be handed over to its agency's repository. If its file was downloaded already,
          download it again after this edit and commit that one: at the handover the file is the truth, and what it does
          not say is replaced.
        </AlertBanner>
      )}
    </div>
  );
}

/** Rename… on a definition's panel (2.7.1 NM). A definition marked to move
 *  to its repository is not renamed (the server refuses, `move_marked`): the
 *  button is there, disabled, and says why (FX-7). */
export function RenameButton({ kind, uid, onClick }: { kind: "job" | "workflow"; uid: string | null | undefined; onClick: () => void }) {
  const { data } = useMove(kind, uid, undefined, true);
  const marked = data?.mark?.direction === "handover";
  return (
    <Btn
      small
      onClick={onClick}
      disabled={marked}
      title={marked ? `This ${kind} is marked to be handed over to its repository: withdraw the mark to rename it` : undefined}
    >
      Rename…
    </Btn>
  );
}
