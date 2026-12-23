import { useEffect, useRef, useState, type CSSProperties } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import type { components } from "../../api/schema";
import { useGet, rows } from "../../hooks";
import { c } from "../../theme";
import { CopyButton, Section, fieldLabelStyle } from "../../components/ui";
import { Btn, DetailLabel, Modal, csrfHeader, detailBoxStyle, errMsg, inputStyle, labelStyle } from "./ui";
import { When } from "../../components/When";
import { fmtStamp, fmtStampFull } from "../../utils/datetime";
import { byCount } from "../../utils/words";
import { runnerStatusWord } from "../runners/status";

// Keys by runner (2.5.7 RK6, the SSH Keys tab's half): which runners a key
// reaches, assigning them, revoking the key, and testing a login with it.
// What the server decides (RK1 to RK5) is only shown here: who may assign is
// the row's canAssign, and the dialogs send what the person chose.

type Credential = components["schemas"]["SshCredential"];
type Runner = components["schemas"]["Runner"];

/** One runner a key is assigned to (GET /ssh/credentials/{id}/runners). */
export interface KeyRunner {
  runnerId: string;
  runnerName: string;
  grantedBy?: string;
  grantedAt?: string;
  gone?: boolean;
  lastUsedAt?: string;
  lastTraceId?: string;
  lastTestStatus?: string;
  lastTestAt?: string;
}

/**
 * The Runners column: which runners a key may be handed. An unrestricted key
 * (from before 2.5.7, until first assigned) reaches every runner of its agency
 * and carries a marker, which is what the key_unrestricted notice points at;
 * a restricted key with none reaches no runner.
 */
export function KeyRunnersCell({ cred }: { cred: Credential }) {
  const names = cred.runners ?? [];
  const chip = (background: string, color: string): CSSProperties => ({
    display: "inline-flex",
    padding: "2px 8px",
    borderRadius: c.radiusChip,
    fontSize: c.fontXs,
    fontWeight: 600,
    background,
    color,
  });
  if (!cred.runnerRestricted) {
    return (
      <span title="Any runner of its agency can be handed this key. Assign runners to restrict it (this cannot be undone)." style={chip(`${c.warning}22`, c.warning)}>
        Unrestricted
      </span>
    );
  }
  // Restricted and assigned to no runner: no run is handed it, so it stands
  // out in the warning colour.
  if (names.length === 0) {
    return (
      <span title="Restricted, and assigned to no runner: no run is handed it. Assign runners to use it." style={chip(`${c.warning}22`, c.warning)}>
        Restricted · none
      </span>
    );
  }
  // The runners it is assigned to are in the title; the panel lists them.
  return (
    <span title={`Restricted to ${names.join(", ")}`} style={chip(`${c.primary}22`, c.primary)}>
      Restricted
    </span>
  );
}

/** The runners of one agency (by name, as a key row names its owner), the
 * agents and the local runner when it is that agency's. */
export function useAgencyRunners(ownerName: string | undefined, dep = 0): { runners: Runner[]; loading: boolean } {
  const q = useGet<unknown>(() => api.GET("/runners"), [dep]);
  const all = rows<Runner>(q.data);
  return { runners: all.filter((r) => r.ownerAgency?.name === ownerName), loading: q.loading };
}

const STATUS_RANK: Record<string, number> = { online: 0, degraded: 1, draining: 2 };

/**
 * A runner as a picker offers it. A re-enrolled agent leaves its old rows,
 * offline, under the same name (found on the dev stack, 2026-12-13: eleven
 * runners named for one host, one of them live), so a name alone cannot tell
 * which to tick. Live runners come first, then by last heartbeat; each says
 * whether it is online and, when not, when it was last seen; and a name more
 * than one runner holds carries the end of each one's id.
 */
export interface PickerRunner {
  runner: Runner;
  /** The name, with the end of the id when the name is shared. */
  label: string;
  /** Online, or the status and when it was last seen. */
  state: string;
}

export function pickerRunners(runners: Runner[]): PickerRunner[] {
  const count = new Map<string, number>();
  for (const r of runners) count.set(r.name ?? "", (count.get(r.name ?? "") ?? 0) + 1);
  const rank = (r: Runner) => STATUS_RANK[r.status ?? ""] ?? 3;
  return [...runners]
    .sort(
      (a, b) =>
        rank(a) - rank(b) ||
        (b.lastHeartbeatAt ?? "").localeCompare(a.lastHeartbeatAt ?? "") ||
        (a.name ?? "").localeCompare(b.name ?? ""),
    )
    .map((r) => {
      const name = r.name ?? "";
      const shared = (count.get(name) ?? 0) > 1 && !!r.id;
      const status = r.status ? runnerStatusWord(r.status) : "status unknown";
      return {
        runner: r,
        label: shared ? `${name} (…${r.id!.slice(-6)})` : name,
        state: r.status === "online" ? "online" : `${status} · last seen ${r.lastHeartbeatAt ? fmtStampFull(r.lastHeartbeatAt) : "never"}`,
      };
    });
}

/** The words beside a picker's runner. */
function RunnerPickState({ p }: { p: PickerRunner }) {
  return (
    <span style={{ color: c.textSec, fontSize: c.fontXs }}>
      {p.runner.kind === "server" ? "the local runner · " : ""}
      {p.state}
    </span>
  );
}

const TEST_WORDS: Record<string, string> = {
  queued: "Waiting for the runner to ask for its work (an idle runner asks about once a minute).",
  delivered: "The runner has been told; waiting for it to fetch the key.",
  handed: "The runner has the key and is logging in…",
  connected: "Logged in. This runner can reach the host with this key.",
  host_key_untrusted: "The runner does not trust this host's key: approve it under the runner's Trusted host keys, then test again.",
  auth_refused: "The host refused the key: its public key is not in the account's authorized_keys, or the account is not the one it is in.",
  unreachable: "The runner could not reach the host: check its address and port, or a firewall.",
  timed_out: "No answer in time.",
  refused: "The server did not hand the key to the runner.",
};
/** How long the dialog reads a test: past the server's limits (RK4: two
 * minutes queued, one minute after delivery). */
export const TEST_READ_MS = 4 * 60 * 1000;
const TEST_FINAL = new Set(["connected", "host_key_untrusted", "auth_refused", "unreachable", "timed_out", "refused"]);

/** A test's status in words, for the key's runner list. */
export function testWords(status?: string): string {
  if (!status) return "";
  return status.replace(/_/g, " ");
}

/**
 * The connection test (RK-8): a runner logs in to one host with one key, as a
 * run would, and says how it went. The dialog asks the server, then reads the
 * test until it ends. `keys` is the one key when opened from a key, or the
 * runner's assigned keys when opened from a runner.
 */
export function ConnectionTestDialog({
  runner,
  keys,
  onClose,
  pollMs = 1000,
}: {
  runner: { id: string; name: string };
  keys: { id: string; label: string }[];
  onClose: () => void;
  pollMs?: number;
}) {
  const [keyId, setKeyId] = useState(keys.length === 1 ? keys[0].id : "");
  const [host, setHost] = useState("");
  const [scope, setScope] = useState("");
  const [user, setUser] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [test, setTest] = useState<{ id: string; status: string; detail?: string | null } | null>(null);
  // False once the dialog stops reading the test (an error, or no final answer
  // by the deadline): the test is then no longer "in flight" here, and the
  // person may ask again.
  const [reading, setReading] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => () => {
    if (timer.current) clearTimeout(timer.current);
  }, []);

  const poll = (testId: string, deadline: number) => {
    timer.current = setTimeout(async () => {
      const { data, error } = await api.GET("/runners/{runnerId}/connection-tests/{testId}", {
        params: { path: { runnerId: runner.id, testId } },
      });
      if (error) {
        setErr(`Could not read the test: ${errMsg(error)}`);
        setReading(false);
        return;
      }
      const t = data as { id: string; status: string; detail?: string | null };
      setTest(t);
      if (TEST_FINAL.has(t.status)) {
        setReading(false);
      } else if (Date.now() < deadline) {
        poll(testId, deadline);
      } else {
        setErr("No answer in time: the runner may be offline, or slow to ask for its work. Its last state is shown above.");
        setReading(false);
      }
    }, pollMs);
  };

  const start = async () => {
    if (!keyId || !host.trim()) {
      setErr("Choose a key and name a host");
      return;
    }
    setBusy(true);
    setErr("");
    setTest(null);
    const { data, error } = await api.POST("/runners/{runnerId}/connection-tests", {
      params: { path: { runnerId: runner.id }, header: csrfHeader },
      body: { credentialId: keyId, host: host.trim(), ...(scope.trim() ? { scope: scope.trim() } : {}), ...(user.trim() ? { user: user.trim() } : {}) },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    const t = data as { id: string; status: string };
    setTest(t);
    setReading(true);
    // Past the server's own limits (two minutes waiting to be picked up, one
    // to log in), so the server's timed_out is what the dialog shows.
    poll(t.id, Date.now() + TEST_READ_MS);
  };

  const done = test && (TEST_FINAL.has(test.status) || !reading);
  const good = test?.status === "connected";
  return (
    <Modal
      title={`Test a connection from ${runner.name}`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
          <Btn onClick={onClose}>Close</Btn>
          <Btn primary onClick={start} disabled={busy || (!!test && !done)}>
            {busy ? "Asking…" : test && !done ? "Testing…" : done ? "Test again" : "Test"}
          </Btn>
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
        <div style={{ fontSize: c.fontSm, color: c.textSec }}>
          The runner logs in to the host with the key, as a run would (its own known_hosts), runs
          nothing, and says how it went. The key is handed to the runner for this test only, and the handover is recorded in
          the key's usage.
        </div>
        <div>
          <label style={labelStyle()} htmlFor="ct-key">Key</label>
          <select id="ct-key" value={keyId} onChange={(e) => setKeyId(e.target.value)} style={inputStyle()} disabled={keys.length === 1}>
            {keys.length !== 1 && <option value="">Choose a key…</option>}
            {keys.map((k) => (
              <option key={k.id} value={k.id}>
                {k.label}
              </option>
            ))}
          </select>
        </div>
        <div>
          <label style={labelStyle()} htmlFor="ct-host">Host</label>
          <input id="ct-host" value={host} onChange={(e) => setHost(e.target.value)} placeholder="web01" style={inputStyle()} />
          <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4 }}>A host record's name: one of the scope's when a scope is named, else one written by hand for the agency.</div>
        </div>
        <div style={{ display: "flex", gap: 12 }}>
          <div style={{ flex: 1 }}>
            <label style={labelStyle()} htmlFor="ct-scope">Scope (optional)</label>
            <input id="ct-scope" value={scope} onChange={(e) => setScope(e.target.value)} style={inputStyle()} />
          </div>
          <div style={{ flex: 1 }}>
            <label style={labelStyle()} htmlFor="ct-user">Log in as (optional)</label>
            <input id="ct-user" value={user} onChange={(e) => setUser(e.target.value)} placeholder="the record's user" style={inputStyle()} />
          </div>
        </div>
        {test && (
          <div role="status" style={{ ...detailBoxStyle(), borderLeft: `3px solid ${done ? (good ? c.success : c.danger) : c.border}` }}>
            <div style={{ fontWeight: 600, fontSize: c.fontSm, color: TEST_FINAL.has(test.status) ? (good ? c.success : c.danger) : c.text }}>{testWords(test.status)}</div>
            <div style={{ fontSize: c.fontSm, color: c.textSec, marginTop: 4 }}>{TEST_WORDS[test.status] ?? ""}</div>
            {test.detail && <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 6, fontFamily: c.mono }}>{test.detail}</div>}
          </div>
        )}
        {err && <div style={{ fontSize: c.fontSm, color: c.danger }}>{err}</div>}
      </div>
    </Modal>
  );
}

/** Assigning a key's runners (RK-1 to RK-4): the agency's runners, ticked. A
 * key that is not restricted yet becomes so with its first runner, for good,
 * and the dialog says which runners lose it before it is saved. */
export function AssignKeyRunnersDialog({
  cred,
  current,
  onClose,
  onSaved,
}: {
  cred: Credential;
  current: KeyRunner[];
  onClose: () => void;
  onSaved: (text: string) => void;
}) {
  const { runners, loading } = useAgencyRunners(cred.ownerAgency);
  // Every current assignment starts ticked, a gone runner's too: its row is
  // what Restore placement hands to the runner that replaces it (RK-15), so a
  // save made to add one runner must not drop it. A person removes it by
  // unticking.
  const [picked, setPicked] = useState<string[]>(current.map((r) => r.runnerId));
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const toggle = (id: string) => setPicked((p) => (p.includes(id) ? p.filter((x) => x !== id) : [...p, id]));
  const gone = current.filter((r) => r.gone);
  const restricting = !cred.runnerRestricted && picked.length > 0;
  const offered = pickerRunners(runners);
  const losing = offered.filter((p) => p.runner.id && !picked.includes(p.runner.id)).map((p) => p.label);

  const save = async () => {
    if (restricting && !confirming) {
      setConfirming(true);
      return;
    }
    setBusy(true);
    setErr("");
    const { error } = await api.PUT("/ssh/credentials/{credentialId}/runners", {
      params: { path: { credentialId: cred.id }, header: csrfHeader },
      // The ticked list, once each: a gone runner kept is in it already.
      body: { runnerIds: [...new Set(picked)] },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    onSaved(`Runners of ${cred.label} saved`);
  };

  return (
    <Modal
      title={`Runners that may be handed ${cred.label}`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
          {err && <div style={{ fontSize: c.fontSm, color: c.danger }}>{err}</div>}
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            <Btn onClick={onClose} disabled={busy}>
              Cancel
            </Btn>
            <Btn primary onClick={save} disabled={busy}>
              {busy ? "Saving…" : confirming ? "Restrict the key" : "Save"}
            </Btn>
          </div>
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
        <div style={{ fontSize: c.fontSm, color: c.textSec }}>
          A restricted key is handed only to the runners ticked here, and to no runner when none is. Runners of {cred.ownerAgency ?? "its agency"} only.
        </div>
        {loading && <div style={{ color: c.textSec }}>Loading runners…</div>}
        {!loading && runners.length === 0 && <div style={{ color: c.textSec }}>{cred.ownerAgency ?? "This agency"} has no runner.</div>}
        {offered.map((p) => (
          <label key={p.runner.id} style={{ display: "flex", gap: 8, alignItems: "center", fontSize: c.fontSm }}>
            <input
              type="checkbox"
              checked={!!p.runner.id && picked.includes(p.runner.id)}
              onChange={() => p.runner.id && toggle(p.runner.id)}
              aria-label={`Assign ${p.label}`}
            />
            {p.label}
            <RunnerPickState p={p} />
          </label>
        ))}
        {gone.map((g) => (
          <label key={g.runnerId} style={{ display: "flex", gap: 8, alignItems: "center", fontSize: c.fontSm, color: c.textSec }}>
            <input type="checkbox" checked={picked.includes(g.runnerId)} onChange={() => toggle(g.runnerId)} aria-label={`Keep ${g.runnerName}, which has gone`} />
            {g.runnerName} <span>(gone: the runner no longer exists; kept, Restore placement hands its keys to the runner that replaces it)</span>
          </label>
        ))}
        {confirming && (
          <div role="alert" style={{ ...detailBoxStyle(), borderLeft: `3px solid ${c.warning}`, fontSize: c.fontSm }}>
            <strong>This restricts {cred.label} for good.</strong> From now on it is handed only to the runners you ticked
            {losing.length > 0 ? (
              <>
                ; <strong>{losing.join(", ")}</strong> {byCount(losing.length, "loses", "lose")} it
              </>
            ) : null}
            . A restricted key is never made unrestricted again.
          </div>
        )}
      </div>
    </Modal>
  );
}

interface Revocation {
  label: string;
  wasRestricted: boolean;
  removed: { runnerName: string }[];
  runsInFlight: { traceId: string; jobName: string; scope?: string; runnerName?: string; stopped: boolean; notStopped?: string }[];
  publicKey?: string;
  fingerprint?: string;
  usedInScopes: string[];
  note: string;
}

/** Revoke (RK-14): one act that closes the key to every runner, and an answer
 * that says what it could not do. */
export function RevokeKeyDialog({
  cred,
  onClose,
  onRevoked,
  onReplace,
}: {
  cred: Credential;
  onClose: () => void;
  onRevoked: (text: string) => void;
  /** Opens the key's edit form, where a stored key's material is replaced (RK-14). */
  onReplace?: () => void;
}) {
  const external = cred.source === "vault";
  const [stopRuns, setStopRuns] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [result, setResult] = useState<Revocation | null>(null);

  const revoke = async () => {
    setBusy(true);
    setErr("");
    const { data, error } = await api.POST("/ssh/credentials/{credentialId}/revoke", {
      params: { path: { credentialId: cred.id }, header: csrfHeader },
      body: { stopRuns },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setResult(data as Revocation);
  };

  if (result) {
    return (
      <Modal
        title={`${result.label} revoked`}
        onClose={() => onRevoked(`SSH key revoked: ${result.label}`)}
        footer={
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            {!external && onReplace && (
              <Btn
                onClick={() => {
                  onRevoked(`SSH key revoked: ${result.label}`);
                  onReplace();
                }}
              >
                Replace the key…
              </Btn>
            )}
            <Btn primary onClick={() => onRevoked(`SSH key revoked: ${result.label}`)}>
              Done
            </Btn>
          </div>
        }
      >
        <div style={{ display: "flex", flexDirection: "column", gap: 12, fontSize: c.fontSm }}>
          <div>
            No runner is handed {result.label} any more
            {result.removed.length > 0 ? ` (it was assigned to ${result.removed.map((r) => r.runnerName).join(", ")})` : ""}.
          </div>
          {result.runsInFlight.length > 0 && (
            <div>
              <DetailLabel>Runs that were handed it and were running</DetailLabel>
              <ul style={{ margin: 0, paddingLeft: 18 }}>
                {result.runsInFlight.map((r) => (
                  <li key={r.traceId}>
                    <Link style={{ color: c.primary }} to={`/runs?trace=${encodeURIComponent(r.traceId)}`}>{r.jobName}</Link>
                    {r.runnerName ? ` on ${r.runnerName}` : ""} — {r.stopped ? "stopped" : r.notStopped ? `not stopped: ${r.notStopped}` : "still running"}
                  </li>
                ))}
              </ul>
            </div>
          )}
          <div role="note" style={{ ...detailBoxStyle(), borderLeft: `3px solid ${c.warning}` }}>
            {result.note}
          </div>
          <div style={{ color: c.textSec }}>
            {external
              ? `${result.label} is read from its agency's secret store: replace it there, and the next run reads the new key. Its runners can then be assigned again.`
              : `Replace the key (a new private key) to end access everywhere: its runners can then be assigned again.`}
          </div>
          {result.publicKey && (
            <div>
              <DetailLabel action={<CopyButton text={result.publicKey} variant="text" ariaLabel="Copy the public key line" />}>The line to remove from authorized_keys</DetailLabel>
              <div style={{ ...detailBoxStyle(), fontFamily: c.mono, fontSize: c.fontXs, wordBreak: "break-all" }}>{result.publicKey}</div>
            </div>
          )}
          <div>
            <DetailLabel>Used in (not a complete list)</DetailLabel>
            <div style={{ color: c.textSec }}>
              {result.usedInScopes.length > 0
                ? `Scopes ${result.usedInScopes.join(", ")}: remove the line on their hosts.`
                : "No use with a scope is recorded."}{" "}
              <strong>This is not every host the key is on.</strong> Uses are recorded with their scope only since the upgrade
              to 2.5.7, older records are deleted after the retention window, and a key can be in authorized_keys on hosts no run
              ever reached. Check every host the key may have been put on, or replace the key, which ends access everywhere.
            </div>
          </div>
        </div>
      </Modal>
    );
  }

  return (
    <Modal
      title={`Revoke ${cred.label}`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
          {err && <div style={{ fontSize: c.fontSm, color: c.danger }}>{err}</div>}
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            <Btn onClick={onClose} disabled={busy}>
              Cancel
            </Btn>
            <Btn danger onClick={revoke} disabled={busy}>
              {busy ? "Revoking…" : "Revoke"}
            </Btn>
          </div>
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 12, fontSize: c.fontSm }}>
        <div>
          Revoking closes {cred.label} to every runner: it is restricted for good and every runner assignment is removed, so no
          run is handed it from now on.
        </div>
        <div style={{ color: c.textSec }}>
          It cannot take back a copy a runner was already handed, and it does not remove the public key from any host. The answer
          lists the runs that were handed it and the scopes it was used in, and shows the line to remove from authorized_keys;
          that list of scopes is not complete (uses carry their scope only since 2.5.7, and old records are deleted).
          Replacing the key (a new private key) ends access everywhere.
        </div>
        <label style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <input type="checkbox" checked={stopRuns} onChange={(e) => setStopRuns(e.target.checked)} />
          Also stop the runs that were handed it and are still running (where you may stop runs)
        </label>
      </div>
    </Modal>
  );
}

/** A column heading of this small table: a field's label. */
const fieldHead = (): CSSProperties => ({ ...fieldLabelStyle("0"), display: "table-cell", padding: "0 12px 6px 0" });

/**
 * The key's runners (RK-19): who it is assigned to, the last run on each that
 * was handed it and the last connection test there; and, for whoever may
 * assign it, assigning, revoking and testing.
 */
export function KeyRunnersPanel({ cred, onChanged, onReplace }: { cred: Credential; onChanged: (text: string) => void; onReplace?: () => void }) {
  const [dep, setDep] = useState(0);
  const q = useGet<unknown>(() => api.GET("/ssh/credentials/{credentialId}/runners", { params: { path: { credentialId: cred.id } } }), [dep, cred.id]);
  const answer = q.data as { restricted?: boolean; canAssign?: boolean; runners?: KeyRunner[] } | undefined;
  const list = answer?.runners ?? [];
  const canAssign = !!answer?.canAssign;
  // A connection test is an agent's (RK-8): the local runner has none.
  const { runners: agencyRunners } = useAgencyRunners(cred.ownerAgency, dep);
  const isLocal = (id: string) => agencyRunners.some((r) => r.id === id && r.kind === "server");
  const [assigning, setAssigning] = useState(false);
  const [revoking, setRevoking] = useState(false);
  const [testing, setTesting] = useState<KeyRunner | null>(null);
  const done = (text: string) => {
    setAssigning(false);
    setRevoking(false);
    setDep((n) => n + 1);
    onChanged(text);
  };

  // What was read stands while it is read again: the section must not open and fold.
  const read = !!answer;
  return (
    <>
    <Section
        title={`Runners${list.length ? ` (${list.length})` : ""}`}
        collapseId="keys.runners"
        // Restricted to none is what a new key is; any runner of the agency is a
        // warning, so it is a mark and the section stays open.
        unset={!read ? undefined : !!answer?.restricted && list.length === 0 && "None: no run is handed it"}
        mark={read && !answer?.restricted ? "⚠ any runner of its agency" : undefined}
        actions={
          canAssign ? (
            <>
              <Btn small onClick={() => setAssigning(true)} ariaLabel="Assign runners">
                Assign…
              </Btn>
              <Btn small dangerQuiet onClick={() => setRevoking(true)}>
                Revoke…
              </Btn>
            </>
          ) : undefined
        }
      >
        {q.loading && !answer && <div style={{ color: c.textSec, fontSize: c.fontSm }}>Loading…</div>}
        {!q.loading && !answer && q.error && (
          <div style={{ color: c.danger, fontSize: c.fontSm }}>Could not read its runners: {q.error}</div>
        )}
        {!q.loading && answer && !answer.restricted && (
          <div style={{ fontSize: c.fontSm, color: c.warning }}>
            Any runner of {cred.ownerAgency ?? "its agency"} can be handed this key. Assign runners to restrict it to them.
          </div>
        )}
        {!q.loading && answer?.restricted && list.length === 0 && (
          <div style={{ fontSize: c.fontSm, color: c.textSec }}>Restricted, and assigned to no runner: no run is handed it.</div>
        )}
        {list.length > 0 && (
          <table style={{ width: "100%", borderCollapse: "collapse", fontSize: c.fontSm }}>
            <thead>
              <tr style={{ textAlign: "left" }}>
                <th style={fieldHead()}>Runner</th>
                <th style={fieldHead()}>Last handed to a run</th>
                <th style={fieldHead()}>Last connection test</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {list.map((r) => (
                <tr key={r.runnerId}>
                  <td>
                    {r.runnerName}
                    {r.gone && <span style={{ color: c.textSec }}> (gone)</span>}
                  </td>
                  <td>{r.lastTraceId ? <Link style={{ color: c.primary }} to={`/runs?trace=${encodeURIComponent(r.lastTraceId)}`}><When iso={r.lastUsedAt} /></Link> : <span style={{ color: c.textMuted }}>—</span>}</td>
                  <td>{r.lastTestStatus ? `${testWords(r.lastTestStatus)} · ${fmtStamp(r.lastTestAt)}` : <span style={{ color: c.textMuted }}>—</span>}</td>
                  <td style={{ textAlign: "right" }}>
                    {canAssign && !r.gone && !isLocal(r.runnerId) && (
                      <Btn small onClick={() => setTesting(r)} ariaLabel={`Test a connection from ${r.runnerName} with ${cred.label}`}>
                        Test…
                      </Btn>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
    </Section>
      {assigning && <AssignKeyRunnersDialog cred={cred} current={list} onClose={() => setAssigning(false)} onSaved={done} />}
      {revoking && <RevokeKeyDialog cred={cred} onClose={() => setRevoking(false)} onRevoked={done} onReplace={onReplace} />}
      {testing && (
        <ConnectionTestDialog
          runner={{ id: testing.runnerId, name: testing.runnerName }}
          keys={[{ id: cred.id, label: cred.label }]}
          onClose={() => {
            setTesting(null);
            setDep((n) => n + 1);
          }}
        />
      )}
    </>
  );
}

/** The create form's runners (question 234): a new key is handed only to the
 * runners picked, and to none until some are. */
export function NewKeyRunnersPicker({
  agencyName,
  picked,
  onChange,
}: {
  agencyName: string | undefined;
  picked: string[];
  onChange: (ids: string[]) => void;
}) {
  const { runners, loading } = useAgencyRunners(agencyName);
  // A change of the creating agency clears the picks: another agency's runners
  // are not offered, so they could not be unticked, and the server refuses them.
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    onChange([]);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [agencyName]);
  if (!agencyName) return null;
  return (
    <div>
      <label style={labelStyle()}>Runners that may be handed it</label>
      {loading && <div style={{ color: c.textSec, fontSize: c.fontSm }}>Loading runners…</div>}
      {!loading && runners.length === 0 && <div style={{ color: c.textSec, fontSize: c.fontSm }}>{agencyName} has no runner yet.</div>}
      <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
        {pickerRunners(runners).map((p) => {
          const id = p.runner.id;
          return (
            <label key={id} style={{ display: "flex", gap: 6, alignItems: "center", fontSize: c.fontSm }}>
              <input
                type="checkbox"
                checked={!!id && picked.includes(id)}
                onChange={() => id && onChange(picked.includes(id) ? picked.filter((x) => x !== id) : [...picked, id])}
                aria-label={`Hand it to ${p.label}`}
              />
              {p.label}
              <RunnerPickState p={p} />
            </label>
          );
        })}
      </div>
      <div style={{ fontSize: c.fontXs, color: c.textSec, marginTop: 4 }}>
        A new key reaches only the runners picked here; with none picked, no runner is handed it until you assign one.
      </div>
    </div>
  );
}
