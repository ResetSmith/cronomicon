import { useEffect, useState, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { api, csrfHeader, errMsg, fetchCapabilities } from "../../api/client";
import type { components } from "../../api/schema";
import { useGet } from "../../hooks";
import { c } from "../../theme";
import { Btn, ConfirmDialog, InlineLoading, Modal, inputStyle } from "../../components/ui";
import { SETUP_ACTION_WORDS, setupActionWords, type SetupAction } from "./setupWords";
import { FreezeNote } from "../freezes/FreezeNote";
import type { FreezeInForceView } from "../freezes/freezeWords";
import { byCount, count } from "../../utils/words";

// A scope's SSH certificates (2.5.8 SC6b; SC-8, SC-19 to SC-21): how its
// hosts are reached, its readiness table with the setup runs' readings and
// notes, its break-glass key, the setup runs (Prepare hosts, Prepare new
// hosts, Publish the next CA, a new break-glass key, Retire the static key)
// and the switch both ways. What a reader without configureApp sees is the
// scope's choice alone: the readiness route is configureApp's.

/** What the panel reads of a scope (the Scopes tab's row, or the API's Scope). */
type Scope = {
  id?: string;
  scope?: string;
  name?: string | null;
  sshAuth?: "key" | "certificate";
  agencies?: { id: string; name: string }[];
  boundRunners?: { runnerId: string }[];
  /** On a certificate scope, the logins a runner's grant covers there (SC6d). */
  certLogins?: string[];
};
type Runner = components["schemas"]["Runner"];
type CAState = components["schemas"]["AgencySSHCAState"];
type SshKey = components["schemas"]["SshCredential"];

type Note = { subject: string; state: string; detail?: string };
type HostRow = {
  host: string;
  state: string;
  detail?: string;
  testedAt?: string;
  fips?: boolean;
  breakGlass?: string;
  breakGlassFingerprint?: string;
  retiredPresent?: string[];
  retire?: Record<string, string>;
  notes?: Note[];
};
type BreakGlass = { publicKey: string; fingerprint: string; recordedBy: string; recordedAt: string };
type RetiredKey = { fingerprint: string; publicKey: string; credentialLabel?: string; retiredBy: string; retiredAt: string; revoked?: boolean };
type Readiness = {
  sshAuth: string;
  slot: string;
  caFingerprint?: string;
  caAlgorithm?: string;
  allReady?: boolean;
  /** The installation has SSH certificates off: setup runs that log in with a certificate are refused ("Answers" row 32). */
  certificatesOff?: boolean;
  hosts: HostRow[];
  breakGlass?: BreakGlass;
  retiredKeys?: RetiredKey[];
  /** The setup run holding the scope's one setup slot, waiting or running (2.5.9 FOa). */
  activeSetupRun?: ActiveSetupRun;
};
type ActiveSetupRun = {
  traceId: string;
  action: string;
  status: string;
  triggeredBy?: string;
  createdAt?: string;
  startedAt?: string;
  runnerName?: string;
  queuedReason?: string;
};
type Action = SetupAction;

/** The readiness table's states, in words (SC-19). */
export const READINESS_WORDS: Record<string, string> = {
  ready: "Ready",
  does_not_trust: "Does not trust the CA yet",
  host_key_untrusted: "The runner does not trust its host key",
  unreachable: "Unreachable",
  fips_ed25519: "In FIPS mode: not ready for an ed25519 CA",
  not_tested: "Not tested yet",
};

const ACTION_WORDS = SETUP_ACTION_WORDS;

const ACTION_HELP: Record<Action, string> = {
  prepare:
    "Puts the agency's CA lines and revoked keys on the hosts, sets sshd's options and reloads it, and installs the break-glass key for the logins below. Then each runner holding a grant tests the hosts with a certificate.",
  prepare_new: "Sets up the hosts of this certificate scope that are not ready yet (added since the switch), logging in with a key.",
  publish_next: "Adds the next CA's line beside the active one, so the hosts trust both before the switch. Then the hosts are tested with the next CA.",
  break_glass: "Installs the scope's break-glass key for the logins below and removes the one it replaced.",
  retire:
    "Removes the ticked keys' lines from every file sshd reads for the logins below, never the break-glass key's, and reads them back. " +
    "It removes static keys only: a retired CA's line is removed by Remove retired CAs from the hosts.",
};

const REMOVE_WIPED_WORDS = "Remove retired CAs from the hosts";
const REMOVE_WIPED_HELP =
  "Rewrites each host's CA file and revoked keys: the line of every CA the agency retired and wiped is removed, and the agency's " +
  "revoked keys are written. It is a Prepare hosts run, so it also keeps sshd's options and the break-glass key as they should be. " +
  "Retire does not do this: it removes static keys only.";
/** The same, on a certificate scope whose hosts do not trust the active CA yet (after an emergency retirement and a new CA). */
const REMOVE_WIPED_NEW_HELP =
  "Rewrites the CA file and revoked keys of each host not ready for the active CA: the line of every CA the agency retired and wiped " +
  "is removed, and the active CA's is written. It is a Prepare new hosts run, so it logs in with a key that is still on the hosts " +
  "(one Retire has not removed); the scope stays on certificates, and the hosts are tested with the new CA after it.";

/** A certificate setup run with no login a runner's grant covers on the scope. */
const NO_GRANTED_LOGIN =
  "No runner holds a certificate grant on this scope: give an agent of the agency a grant for the login on Runners, then start the run.";

/** Where a note on a host says something an administrator must act on. */
function noteWords(n: Note): { text: string; warn: boolean } {
  if (n.subject === "revoked_keys_binary") {
    return {
      text: `The host's revoked-keys file is a binary KRL the setup leaves alone: ${n.detail ?? ""}. The agency's revoked keys it does not revoke are not refused there; add them with ssh-keygen -k -u, then run Prepare hosts again.`,
      warn: true,
    };
  }
  if (n.subject.startsWith("refused:")) {
    return { text: `Not edited for ${n.subject.slice("refused:".length)}: ${n.detail ?? n.state}`, warn: true };
  }
  if (n.subject === "ca_order_broken") return { text: `Another agency's line comes after an ed25519 line in the CA file (${n.detail ?? ""})`, warn: true };
  if (n.subject === "fips_ed25519_skipped") return { text: `FIPS mode: the ed25519 CA ${n.detail ?? ""} was not written`, warn: false };
  if (n.subject === "sshd_options_set") return { text: `sshd options set: ${n.detail ?? ""}`, warn: false };
  if (n.subject === "ca_lines") return { text: `The agency's CA lines on the host: ${(n.detail ?? "").split(",").filter(Boolean).length}`, warn: false };
  if (n.subject === "setup_unreported") {
    return {
      text: `A setup run (${n.detail ?? "run"}) was given this host and ended before it reported for it (stopped, or its runner lost), so the host's files may have changed and these readings may be out of date: run Test the hosts, or the setup again.`,
      warn: true,
    };
  }
  if (n.subject.startsWith("principals:")) {
    const who = n.subject.slice("principals:".length);
    return { text: `Principals file for ${who}: ${n.detail ?? n.state}`, warn: n.state !== "added" && n.state !== "present" };
  }
  return { text: `${n.subject}: ${n.detail ?? n.state}`, warn: false };
}

/** An error's code and its extra lists (hosts, runners), when the server sent them. */
function errParts(error: unknown): { code: string; items: string[] } {
  const out = { code: "", items: [] as string[] };
  if (!error || typeof error !== "object") return out;
  const e = error as { code?: unknown; hosts?: unknown; runners?: unknown; skipped?: unknown };
  if (typeof e.code === "string") out.code = e.code;
  // skipped: no_host_to_set_up's hosts, each with why it was left out (the
  // review of 2.5.8, item 14).
  for (const list of [e.hosts, e.runners, e.skipped]) {
    if (!Array.isArray(list)) continue;
    for (const x of list) {
      if (typeof x === "string") out.items.push(x);
      else if (x && typeof x === "object") {
        const h = x as { host?: string; name?: string; state?: string; detail?: string; reason?: string };
        const what = h.host ?? h.name ?? "";
        const why = h.state ? READINESS_WORDS[h.state] ?? h.state : h.detail ?? h.reason ?? "";
        out.items.push(why ? `${what}: ${why}` : what);
      }
    }
  }
  return out;
}

/** The scope's agency's agents that may take its setup run (the route's own rule, question 256; SC5g). */
export function setupAgents(scope: Scope, runners: Runner[]): Runner[] {
  const owner = scope.agencies?.[0]?.id ?? "";
  const bound = (scope.boundRunners ?? []).map((b) => b.runnerId);
  return runners.filter(
    (r) =>
      r.kind !== "server" &&
      r.ownerAgency?.id === owner &&
      (r.inventory ?? "") !== "local" &&
      (r.capabilities ?? []).includes("ansible") &&
      (bound.length === 0 || bound.includes(r.id ?? "")),
  );
}

/** The agents that may test the scope's hosts with a certificate: its agency's, with the feature, bound when the scope binds (SC-14). */
export function certTestAgents(scope: Scope, runners: Runner[]): Runner[] {
  const owner = scope.agencies?.[0]?.id ?? "";
  const bound = (scope.boundRunners ?? []).map((b) => b.runnerId);
  return runners.filter(
    (r) =>
      r.kind !== "server" &&
      r.ownerAgency?.id === owner &&
      (r.features ?? []).includes("ssh-certificates") &&
      (bound.length === 0 || bound.includes(r.id ?? "")),
  );
}

function Label({ children }: { children: ReactNode }) {
  return <div style={{ fontSize: c.fontXs, fontFamily: c.sansCond, textTransform: "uppercase", letterSpacing: 0.4, color: c.textMuted, marginBottom: 6 }}>{children}</div>;
}

function Para({ children, tone }: { children: ReactNode; tone?: "muted" | "warning" | "danger" | "success" }) {
  const color =
    tone === "warning" ? c.warning : tone === "danger" ? c.danger : tone === "success" ? c.success : tone === "muted" ? c.textMuted : c.textSec;
  return <div style={{ fontSize: tone === "muted" ? c.fontXs : c.fontSm, color, lineHeight: 1.6 }}>{children}</div>;
}

function Mono({ children }: { children: ReactNode }) {
  return <span style={{ fontFamily: c.mono, fontVariantNumeric: "tabular-nums", fontSize: c.fontXs, wordBreak: "break-all" }}>{children}</span>;
}

export function ScopeCertificatesField({
  scope,
  canEdit,
  onChanged,
  heading = true,
}: {
  scope: Scope;
  canEdit: boolean;
  onChanged: () => void;
  /** False where the caller's own section header already says which it is (the Scopes panel). */
  heading?: boolean;
}) {
  const mode = scope.sshAuth === "certificate" ? "certificate" : "key";
  return (
    <div style={{ marginTop: heading ? 12 : 0 }}>
      {heading && (
        <>
          <Label>SSH logins</Label>
          <Para>
            {mode === "certificate"
              ? "SSH certificates: each run logs in with a certificate the agency's CA signs for it."
              : "SSH keys: runs log in with the keys their jobs and host records name."}
          </Para>
        </>
      )}
      {canEdit && scope.id != null && <CertificatesPanel scope={scope} mode={mode} onChanged={onChanged} />}
    </div>
  );
}

function CertificatesPanel({ scope, mode, onChanged }: { scope: Scope; mode: "key" | "certificate"; onChanged: () => void }) {
  const scopeId = String(scope.id);
  const owner = scope.agencies?.[0]?.id ?? "";
  const [slot, setSlot] = useState<"active" | "next">("active");
  const [bump, setBump] = useState(0);
  // The switch and Retire are judged on the ACTIVE CA whatever the table
  // shows (the server's rule, SC-19): its readiness is always read; the next
  // CA's only when chosen (the review of SC6, finding 4).
  const rdActive = useGet<Readiness>(
    () => api.GET("/scopes/{scopeId}/certificate-readiness", { params: { path: { scopeId }, query: { slot: "active" } } }),
    [scopeId, bump],
  );
  const rdNext = useGet<Readiness>(
    () =>
      slot === "next"
        ? api.GET("/scopes/{scopeId}/certificate-readiness", { params: { path: { scopeId }, query: { slot: "next" } } })
        : Promise.resolve({ data: undefined }),
    [scopeId, slot, bump],
  );
  const rd = slot === "next" ? rdNext : rdActive;
  const ca = useGet<CAState>(
    () => (owner ? api.GET("/agencies/{agencyId}/ssh-ca", { params: { path: { agencyId: owner } } }) : Promise.resolve({ data: undefined })),
    [owner, bump],
  );
  const runners = useGet<Runner[]>(() => api.GET("/runners"), []);
  const [action, setAction] = useState<Action | null>(null);
  // SC7e: "Remove retired CAs from the hosts" is a Prepare hosts run, said as
  // its own action: it is what takes a retired CA's line off the hosts.
  const [removeWiped, setRemoveWiped] = useState(false);
  const [testing, setTesting] = useState(false);
  const [switching, setSwitching] = useState<"certificate" | "key" | null>(null);
  const [notice, setNotice] = useState<ReactNode>(null);
  const [stopping, setStopping] = useState<ActiveSetupRun | null>(null);
  const reload = () => setBump((b) => b + 1);

  const issuers = Array.isArray(ca.data?.issuers) ? ca.data.issuers : [];
  const hasActive = issuers.some((i) => i.slot === "active");
  const hasNext = issuers.some((i) => i.slot === "next");
  useEffect(() => {
    if (!hasNext && slot === "next") setSlot("active");
  }, [hasNext, slot]);

  if (rd.loading && !rd.data) return <InlineLoading what="the scope's certificate readiness" />;
  if (rd.error || !rd.data) return <Para tone="danger">{rd.error ?? "Not available."}</Para>;
  const r = rd.data;
  const hosts = Array.isArray(r.hosts) ? r.hosts : [];
  // The gates read the active CA's table.
  const act = rdActive.data;
  const actHosts = act && Array.isArray(act.hosts) ? act.hosts : [];
  const activeAllReady = !!act?.allReady;
  const bgPresentEverywhere = !!act?.breakGlass && actHosts.length > 0 && actHosts.every((h) => h.breakGlass === "present");
  const anyCA = Array.isArray(ca.data?.cas) && ca.data.cas.length > 0;
  // SC7e: which hosts still trust a CA the agency retired and wiped, from the
  // CA lines the last run that wrote the file left there (note ca_lines).
  const wiped = Array.isArray(ca.data?.wipedFingerprints) ? ca.data.wipedFingerprints : [];
  const linesOf = (h: HostRow) => (h.notes ?? []).find((n) => n.subject === "ca_lines");
  const stillTrusting = actHosts
    .map((h) => ({ host: h.host, cas: (linesOf(h)?.detail ?? "").split(",").filter((fp) => wiped.includes(fp)) }))
    .filter((x) => x.cas.length > 0);
  const unrecorded = actHosts.filter((h) => !linesOf(h)).length;
  // On a certificate scope whose hosts do not all trust the active CA (an
  // emergency retirement, then a new CA), a run that logs in with a
  // certificate cannot reach them: the removal is a Prepare new hosts run,
  // which logs in with a key and takes exactly the hosts not ready (its CA
  // file is rewritten as Prepare hosts rewrites it). The scope stays on
  // certificates.
  const removeAction: Action = mode === "certificate" && actHosts.some((h) => h.state !== "ready") ? "prepare_new" : "prepare";
  const offerRemoveWiped = wiped.length > 0 && (stillTrusting.length > 0 || (mode === "certificate" && unrecorded > 0));
  const agents = Array.isArray(runners.data) ? setupAgents(scope, runners.data) : null;
  const noAgent =
    agents && agents.length === 0
      ? "No agent of the scope's agency that runs Ansible from Cronomicon's inventory may serve this scope: set the hosts up with the published playbook (ssh-certificates-setup.yml) and your own configuration management."
      : "";

  const actions: Action[] =
    mode === "certificate"
      ? ["prepare", "prepare_new", ...(hasNext ? (["publish_next"] as Action[]) : []), "break_glass", "retire"]
      : ["prepare", ...(hasNext ? (["publish_next"] as Action[]) : []), "break_glass"];
  const certificatesOff = !!act?.certificatesOff;
  // One setup run at a time per scope (setup_run_busy): while one waits or
  // runs, the others and the switch are held, and it can be stopped here.
  const activeRun = act?.activeSetupRun;
  const busyWhy = activeRun
    ? `A setup run (${setupActionWords(activeRun.action)}) is ${activeRun.status === "running" ? "running" : "waiting"} on this scope: stop it, or let it finish`
    : "";
  const actionWhy = (a: Action): string => {
    if (busyWhy) return busyWhy;
    if (noAgent) return noAgent;
    // A run that logs in with a certificate is refused while certificates are
    // off (every action of a certificate scope but Prepare new hosts).
    if (certificatesOff && mode === "certificate" && a !== "prepare_new") {
      return "SSH certificates are turned off for this installation (Settings → General): a setup run that logs in with a certificate cannot be started until a global administrator turns them on";
    }
    // With no active issuer the route takes only a keyed Prepare hosts or
    // break-glass run, and only while the agency has CAs (one retired in an
    // emergency, whose line such a run removes).
    if (!hasActive && !(mode === "key" && (a === "prepare" || a === "break_glass") && anyCA)) {
      return "The agency has no SSH certificate issuer (Settings → SSH certificates)";
    }
    if (a === "retire" && !activeAllReady) return "Every host must be ready for the active CA first";
    if (a === "retire" && !bgPresentEverywhere) return "The break-glass key must be present on every host first";
    if (a === "break_glass" && !r.breakGlass) return "Record the break-glass key first";
    return "";
  };

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 12, marginTop: 8 }}>
      {!hasActive && !ca.loading && (
        <Para tone="muted">
          {!anyCA
            ? "The agency has no SSH certificate issuer yet: make one on Settings → SSH certificates before preparing the hosts."
            : mode === "certificate"
              ? "The agency has no active CA (an emergency retirement of its only CA leaves none), so no certificate can be signed. Make a new CA on Settings → SSH certificates: Remove retired CAs from the hosts then runs as Prepare new hosts, logging in with a key still on the hosts, takes the retired CA's line off and puts the new one's on, and the scope stays on certificates. If the CA leaked through Cronomicon itself and a new CA kept here is no answer, switch the scope back to keys instead: the removal then runs with a key and no CA. After a Retire neither has a key to log in with: run the published playbook by hand with the break-glass key (the administrator manual says how)."
              : "The agency has no active CA (an emergency retirement of its only CA leaves none). Remove retired CAs from the hosts, a Prepare hosts run that logs in with a key, takes the retired CA's line off; make a new CA on Settings → SSH certificates before preparing the hosts for certificates."}
        </Para>
      )}
      {certificatesOff && mode === "certificate" && (
        <Para tone="muted">
          SSH certificates are turned off for this installation (Settings → General): the setup runs that log in with a certificate cannot
          be started, and turning them off cancelled any that were waiting. Prepare new hosts logs in with a key and is not stopped.
        </Para>
      )}

      {activeRun && (
        <div role="note" style={{ display: "flex", flexDirection: "column", gap: 6 }}>
          <Para tone="warning">
            {setupActionWords(activeRun.action)} is {activeRun.status === "running" ? `running${activeRun.runnerName ? ` on ${activeRun.runnerName}` : ""}` : "waiting for a runner"}
            {activeRun.triggeredBy ? `, started by ${activeRun.triggeredBy}` : ""}. It holds the scope's one setup run: no other setup run,
            and no switch between keys and certificates, starts until it ends.
            {activeRun.status === "queued" && activeRun.queuedReason ? ` Waiting: ${activeRun.queuedReason}` : ""}{" "}
            <Link to={`/history?trace=${encodeURIComponent(activeRun.traceId)}`}>Open the run in History</Link>
          </Para>
          <div>
            <Btn small dangerQuiet onClick={() => setStopping(activeRun)}>
              Stop this setup run…
            </Btn>
          </div>
        </div>
      )}

      {offerRemoveWiped && (
        <div role="note" style={{ display: "flex", flexDirection: "column", gap: 6 }}>
          {stillTrusting.length > 0 ? (
            <Para tone="warning">
              These hosts still trust a CA the agency retired:{" "}
              {stillTrusting.map((x) => `${x.host} (${x.cas.join(", ")})`).join("; ")}. A retired CA's line stays until a setup
              run removes it; Retire does not.
            </Para>
          ) : (
            <Para tone="muted">
              The agency has retired CAs, and {count(unrecorded, "host")} of this scope {byCount(unrecorded, "has", "have")} no record of which CA lines they hold (set up
              before 2.5.8, or by your own tools): they may still trust one.
            </Para>
          )}
          <div>
            <Btn
              small
              primary={stillTrusting.length > 0}
              onClick={() => {
                setRemoveWiped(true);
                setAction(removeAction);
              }}
              disabled={!!actionWhy(removeAction)}
              title={
                actionWhy(removeAction) ||
                (removeAction === "prepare_new"
                  ? "A Prepare new hosts run, logging in with a key, that rewrites the CA file and revoked keys of the hosts not ready for the active CA"
                  : "A setup run that rewrites the hosts' CA file and revoked keys")
              }
            >
              Remove retired CAs from the hosts
            </Btn>
          </div>
        </div>
      )}

      <BreakGlassForm scopeId={scopeId} current={r.breakGlass} onSaved={reload} />

      <div>
        <div style={{ display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap", marginBottom: 6 }}>
          <Label>Readiness{r.caFingerprint ? ` for the ${r.slot} CA (${r.caAlgorithm})` : ""}</Label>
          {r.caFingerprint && (
            <Btn small onClick={() => setTesting(true)} title="Ask an agent of the agency with the ssh-certificates feature, and a grant on this scope, to log in to each host with a certificate">
              Test the hosts…
            </Btn>
          )}
          <Btn small onClick={reload}>
            Refresh
          </Btn>
          {hasNext && (
            <select aria-label="Readiness for which CA" value={slot} onChange={(e) => setSlot(e.target.value as "active" | "next")} style={{ ...inputStyle(), width: 160 }}>
              <option value="active">The active CA</option>
              <option value="next">The next CA</option>
            </select>
          )}
        </div>
        {!r.caFingerprint ? (
          <Para tone="muted">No CA in that slot.</Para>
        ) : (
          <ReadinessTable hosts={hosts} retiredKeys={r.retiredKeys ?? []} />
        )}
      </div>

      <div>
        <Label>Setup runs</Label>
        <div style={{ display: "flex", gap: 8, flexWrap: "wrap" }}>
          {actions.map((a) => {
            const why = actionWhy(a);
            return (
              <Btn
                key={a}
                small
                onClick={() => {
                  setRemoveWiped(false);
                  setAction(a);
                }}
                disabled={!!why}
                title={why || ACTION_HELP[a]}
                dangerQuiet={a === "retire"}
              >
                {ACTION_WORDS[a]}
              </Btn>
            );
          })}
        </div>
        {noAgent && <Para tone="muted">{noAgent}</Para>}
      </div>

      <div>
        <Label>Switch</Label>
        {mode === "key" ? (
          <>
            <Para>
              {activeAllReady
                ? "Every host is ready for the active CA: the scope may move to certificates."
                : "The switch to certificates is offered once every host's latest test shows it ready for the active CA."}
            </Para>
            <div style={{ marginTop: 6 }}>
              <Btn
                small
                primary
                onClick={() => setSwitching("certificate")}
                disabled={!activeAllReady || !hasActive || !!busyWhy}
                title={busyWhy || (!activeAllReady ? "Every host must be ready for the active CA first" : undefined)}
              >
                Switch to certificates
              </Btn>
            </div>
          </>
        ) : (
          <div style={{ marginTop: 6 }}>
            <Btn small dangerQuiet onClick={() => setSwitching("key")} disabled={!!busyWhy} title={busyWhy || undefined}>
              Switch back to keys
            </Btn>
          </div>
        )}
      </div>

      {(Array.isArray(r.retiredKeys) ? r.retiredKeys : []).length > 0 && (
        <div>
          <Label>Retired keys</Label>
          <Para tone="muted">Every later setup run checks that these keys are still gone from the hosts.</Para>
          {(Array.isArray(r.retiredKeys) ? r.retiredKeys : []).map((k) => (
            <div key={k.fingerprint} style={{ fontSize: c.fontSm, color: c.textSec }}>
              {k.credentialLabel || "(a key)"} · <Mono>{k.fingerprint}</Mono> · retired by {k.retiredBy} ·{" "}
              {k.revoked
                ? "revoked: closed to every runner"
                : "kept: still used elsewhere, shared with an agency whose keys the person who retired it does not administer, or reopened since"}
            </div>
          ))}
        </div>
      )}

      {notice && <div role="status">{notice}</div>}

      {stopping && (
        <StopSetupRunDialog
          scopeId={scopeId}
          run={stopping}
          onClose={() => setStopping(null)}
          onStopped={(text) => {
            setStopping(null);
            setNotice(text);
            reload();
          }}
        />
      )}

      {action && (
        <SetupRunDialog
          scope={scope}
          scopeId={scopeId}
          action={action}
          removeWiped={removeWiped}
          mode={mode}
          breakGlass={r.breakGlass}
          onClose={() => setAction(null)}
          onStarted={(text) => {
            setAction(null);
            setNotice(text);
            reload();
          }}
        />
      )}
      {testing && (
        <ReadinessTestDialog
          scopeName={scope.scope ?? ""}
          slot={slot}
          agents={Array.isArray(runners.data) ? certTestAgents(scope, runners.data) : []}
          onClose={() => setTesting(false)}
          onAsked={(text) => {
            setTesting(false);
            setNotice(text);
          }}
        />
      )}
      {switching && (
        <SwitchDialog
          scopeId={scopeId}
          to={switching}
          retiredKeys={r.retiredKeys ?? []}
          onClose={() => setSwitching(null)}
          onDone={() => {
            setSwitching(null);
            reload();
            onChanged();
          }}
        />
      )}
    </div>
  );
}

function ReadinessTable({ hosts, retiredKeys }: { hosts: HostRow[]; retiredKeys: RetiredKey[] }) {
  if (hosts.length === 0) return <Para tone="muted">The scope lists no hosts.</Para>;
  const labelOf = (fp: string) => retiredKeys.find((k) => k.fingerprint === fp)?.credentialLabel || fp;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
      {hosts.map((h) => (
        <div key={h.host} data-testid={`readiness-${h.host}`} style={{ borderTop: `1px solid ${c.border}`, paddingTop: 6, fontSize: c.fontSm }}>
          <div style={{ display: "flex", gap: 10, flexWrap: "wrap", alignItems: "baseline" }}>
            <Mono>{h.host}</Mono>
            <span style={{ color: h.state === "ready" ? c.success : h.state === "not_tested" ? c.textSec : c.warning, fontWeight: 600 }}>
              {READINESS_WORDS[h.state] ?? h.state}
            </span>
            {h.detail && <span style={{ color: c.textSec }}>{h.detail}</span>}
            {h.fips != null && <span style={{ color: c.textMuted }}>FIPS {h.fips ? "on" : "off"}</span>}
            {h.breakGlass && (
              <span style={{ color: h.breakGlass === "present" ? c.textMuted : c.warning }}>break-glass key {h.breakGlass}</span>
            )}
          </div>
          {(h.retiredPresent ?? []).length > 0 && (
            <Para tone="warning">A retired key is back: {(h.retiredPresent ?? []).map(labelOf).join(", ")}</Para>
          )}
          {h.retire &&
            Object.entries(h.retire).map(([fp, st]) => (
              <Para key={fp} tone={st === "gone" ? "muted" : "warning"}>
                Retire: {labelOf(fp)} {st === "gone" ? "gone, as far as the files show" : st === "present" ? "still present" : "not confirmed"}
              </Para>
            ))}
          {(h.notes ?? []).map((n) => {
            const w = noteWords(n);
            return (
              <Para key={n.subject} tone={w.warn ? "warning" : "muted"}>
                {w.text}
              </Para>
            );
          })}
        </div>
      ))}
    </div>
  );
}

function BreakGlassForm({ scopeId, current, onSaved }: { scopeId: string; current?: BreakGlass; onSaved: () => void }) {
  const [open, setOpen] = useState(false);
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  async function save() {
    setBusy(true);
    setErr(null);
    const { error } = await api.PUT("/scopes/{scopeId}/break-glass", {
      params: { path: { scopeId }, header: csrfHeader },
      body: { publicKey: text.trim() },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setOpen(false);
    setText("");
    onSaved();
  }

  return (
    <div>
      <Label>Break-glass key</Label>
      <Para>
        The public half of a key the agency keeps offline, which Cronomicon never holds: a way in when certificates cannot be
        signed. Prepare hosts installs it for the scope's logins; Retire needs it on every host and never removes it. Try it
        once from outside Cronomicon after it is installed.
      </Para>
      {current ? (
        <Para tone="muted">
          <Mono>{current.fingerprint}</Mono> · recorded by {current.recordedBy}
        </Para>
      ) : (
        <Para tone="warning">None recorded.</Para>
      )}
      {open ? (
        <div style={{ display: "flex", flexDirection: "column", gap: 6, marginTop: 6 }}>
          <textarea
            aria-label="Break-glass public key"
            value={text}
            onChange={(e) => setText(e.target.value)}
            placeholder="ssh-ed25519 AAAA… (one public key line, no options)"
            rows={3}
            style={{ ...inputStyle(), fontFamily: c.mono, fontSize: c.fontXs }}
          />
          {current && <Para tone="muted">A new key replaces this one; the next setup run removes the old key's line.</Para>}
          <div style={{ display: "flex", gap: 8 }}>
            <Btn small primary onClick={save} disabled={busy || !text.trim()}>
              {busy ? "Saving…" : "Record the key"}
            </Btn>
            <Btn small onClick={() => setOpen(false)} disabled={busy}>
              Cancel
            </Btn>
          </div>
          {err && <Para tone="danger">{err}</Para>}
        </div>
      ) : (
        <div style={{ marginTop: 6 }}>
          <Btn small onClick={() => setOpen(true)}>
            {current ? "Replace the break-glass key" : "Record the break-glass key"}
          </Btn>
        </div>
      )}
    </div>
  );
}

function SetupRunDialog({
  scope,
  scopeId,
  action,
  removeWiped,
  mode,
  breakGlass,
  onClose,
  onStarted,
}: {
  scope: Scope;
  scopeId: string;
  action: Action;
  /** Said as "Remove retired CAs from the hosts" (a Prepare hosts run). */
  removeWiped?: boolean;
  mode: "key" | "certificate";
  breakGlass?: BreakGlass;
  onClose: () => void;
  onStarted: (text: ReactNode) => void;
}) {
  // A key scope, and Prepare new hosts, connect with a key; a certificate
  // scope with a certificate for the login (question 254).
  const keyed = mode === "key" || action === "prepare_new";
  const granted = Array.isArray(scope.certLogins) ? scope.certLogins : [];
  const keys = useGet<SshKey[]>(() => api.GET("/ssh/credentials"), []);
  // A key's owner is its agency's NAME (RA-15), not its id (the review of SC6, finding 2).
  const ownerName = scope.agencies?.[0]?.name ?? "";
  const agencyKeys = (Array.isArray(keys.data) ? keys.data : []).filter((k) => !ownerName || !k.ownerAgency || k.ownerAgency === ownerName);
  // A key, or a become secret, is the person's to name with Manage Env Vars
  // (the route's 403 otherwise).
  const [canKeys, setCanKeys] = useState<boolean | null>(null);
  useEffect(() => {
    fetchCapabilities().then((caps) => setCanKeys(!!caps.manageEnvVars));
  }, []);
  const keysWhy = canKeys === false ? "Naming a key or a become secret for a run needs the Manage Env Vars permission" : "";
  const retirable = agencyKeys.filter((k) => !!k.publicKey && k.fingerprint !== breakGlass?.fingerprint);
  const [login, setLogin] = useState("");
  const [logins, setLogins] = useState("");
  const [credential, setCredential] = useState("");
  const [become, setBecome] = useState<"none" | "secret">("none");
  const [becomeSecret, setBecomeSecret] = useState("");
  const [principalsFiles, setPrincipalsFiles] = useState(false);
  const [retire, setRetire] = useState<string[]>([]);
  const [understood, setUnderstood] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [errItems, setErrItems] = useState<string[]>([]);
  // 2.5.9 FO-4, FO-9 (question 264): the freezes a refusal names, whether the
  // reader may start the run through them, and the reason held for it.
  const [freezes, setFreezes] = useState<FreezeInForceView[]>([]);
  const [freezesOverridable, setFreezesOverridable] = useState(false);
  const [overrideReason, setOverrideReason] = useState<string | null>(null);

  const extra = logins
    .split(/[\s,]+/)
    .map((l) => l.trim())
    .filter(Boolean);
  const ready =
    !!login.trim() &&
    !(keyed && keysWhy) &&
    (!keyed || !!credential) &&
    (become === "none" || !!becomeSecret.trim()) &&
    (action !== "retire" || (retire.length > 0 && understood));

  async function start() {
    setBusy(true);
    setErr(null);
    setErrItems([]);
    const { data, error } = await api.POST("/scopes/{scopeId}/setup-runs", {
      params: { path: { scopeId }, header: csrfHeader },
      body: {
        action,
        login: login.trim(),
        sshCredential: keyed ? credential : undefined,
        logins: extra.length ? extra : undefined,
        becomeSecret: become === "secret" ? becomeSecret.trim() : undefined,
        principalsFiles: action !== "retire" && principalsFiles ? true : undefined,
        retireKeys: action === "retire" ? retire : undefined,
        freezeOverride: overrideReason !== null ? { reason: overrideReason } : undefined,
      },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      setErrItems(errParts(error).items);
      // The refusal decides: its freezes replace any shown, and a held reason
      // is dropped, to be confirmed again against them.
      const fz = (error as { freezes?: FreezeInForceView[]; overridable?: boolean }).freezes;
      if (fz) {
        setFreezes(fz);
        setFreezesOverridable(!!(error as { overridable?: boolean }).overridable);
        setOverrideReason(null);
      }
      return;
    }
    const skipped = data?.skipped ?? [];
    onStarted(
      <Para tone="success">
        {words} queued for {count((data?.hosts ?? []).length, "host")}
        {skipped.length > 0 && `; skipped ${skipped.map((s) => `${s.host} (${s.reason})`).join(", ")}`}.{" "}
        {data?.traceId && <Link to={`/history?trace=${encodeURIComponent(data.traceId)}`}>Open the run in History</Link>}
      </Para>,
    );
  }

  const words = removeWiped ? REMOVE_WIPED_WORDS : ACTION_WORDS[action];
  return (
    <Modal
      title={`${words} — ${scope.scope}`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
          {err && <Para tone="danger">{err}</Para>}
          {errItems.length > 0 && <Para tone="danger">{errItems.join("; ")}</Para>}
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            <Btn onClick={onClose} disabled={busy}>
              Cancel
            </Btn>
            <Btn primary={action !== "retire"} danger={action === "retire"} onClick={start} disabled={busy || !ready} title={keyed ? keysWhy || undefined : undefined}>
              {busy ? "Starting…" : `Start: ${words}`}
            </Btn>
          </div>
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        <Para>{removeWiped ? (action === "prepare_new" ? REMOVE_WIPED_NEW_HELP : REMOVE_WIPED_HELP) : ACTION_HELP[action]}</Para>
        <FreezeNote
          freezes={freezes}
          offerOverride={freezesOverridable}
          overrideReason={overrideReason}
          onOverride={setOverrideReason}
          onDropOverride={() => setOverrideReason(null)}
          what="this setup run"
        />
        <label style={{ fontSize: c.fontSm, display: "flex", flexDirection: "column", gap: 4 }}>
          Log in as
          {keyed ? (
            <input aria-label="Log in as" value={login} onChange={(e) => setLogin(e.target.value)} placeholder="deploy" style={{ ...inputStyle(), width: 200 }} />
          ) : (
            // A certificate's login is one a runner's grant covers on this
            // scope (the review of 2.5.8, item 6): offered, not typed, as the
            // Run dialog offers connect-as.
            <select
              aria-label="Log in as"
              value={login}
              onChange={(e) => setLogin(e.target.value)}
              disabled={granted.length === 0}
              title={granted.length === 0 ? NO_GRANTED_LOGIN : undefined}
              style={{ ...inputStyle(), width: 200 }}
            >
              <option value="">Choose a login…</option>
              {granted.map((l) => (
                <option key={l} value={l}>
                  {l}
                </option>
              ))}
            </select>
          )}
        </label>
        {!keyed && granted.length === 0 && <Para tone="warning">{NO_GRANTED_LOGIN}</Para>}
        <Para tone="muted">
          {keyed
            ? "The run logs in with the key below: the hosts do not trust a certificate for it yet."
            : "The run logs in with a certificate for this login, which a runner's grant on this scope must cover."}
        </Para>
        {keyed && (
          <label style={{ fontSize: c.fontSm, display: "flex", flexDirection: "column", gap: 4 }}>
            With the key
            <select
              aria-label="With the key"
              value={credential}
              onChange={(e) => setCredential(e.target.value)}
              disabled={!!keysWhy}
              title={keysWhy || undefined}
              style={{ ...inputStyle(), maxWidth: 320 }}
            >
              <option value="">Choose a key…</option>
              {agencyKeys.map((k) => (
                <option key={k.id} value={k.label}>
                  {k.label}
                </option>
              ))}
            </select>
          </label>
        )}
        <label style={{ fontSize: c.fontSm, display: "flex", flexDirection: "column", gap: 4 }}>
          The logins to set up
          <input
            aria-label="The logins to set up"
            value={logins}
            onChange={(e) => setLogins(e.target.value)}
            placeholder="the login above when empty"
            style={{ ...inputStyle(), maxWidth: 320 }}
          />
        </label>
        <fieldset style={{ border: "none", padding: 0, margin: 0, display: "flex", flexDirection: "column", gap: 4 }}>
          <legend style={{ fontSize: c.fontSm, marginBottom: 4 }}>Becoming root</legend>
          <label style={{ fontSize: c.fontSm, display: "flex", gap: 6, alignItems: "center" }}>
            <input type="radio" name="become" checked={become === "none"} onChange={() => setBecome("none")} />
            No password: the login is root or has passwordless sudo
          </label>
          <label style={{ fontSize: c.fontSm, display: "flex", gap: 6, alignItems: "center" }}>
            <input type="radio" name="become" checked={become === "secret"} onChange={() => setBecome("secret")} disabled={!!keysWhy} title={keysWhy || undefined} />
            The password in a secret of the agency
          </label>
          {become === "secret" && (
            <input
              aria-label="The become password's secret"
              value={becomeSecret}
              onChange={(e) => setBecomeSecret(e.target.value)}
              placeholder="secret name"
              style={{ ...inputStyle(), maxWidth: 260 }}
            />
          )}
        </fieldset>
        {action !== "retire" && (
          <label style={{ fontSize: c.fontSm, display: "flex", gap: 6, alignItems: "flex-start", color: c.textSec }}>
            <input type="checkbox" checked={principalsFiles} onChange={(e) => setPrincipalsFiles(e.target.checked)} style={{ marginTop: 3 }} />
            Add the logins to the principals file sshd already reads for them (a file every account shares is left alone)
          </label>
        )}
        {action === "retire" && (
          <>
            <div>
              <div style={{ fontSize: c.fontSm, marginBottom: 4 }}>The keys to retire</div>
              <Para tone="muted">
                Keys Cronomicon holds, with a public key: not a complete list of the keys on the hosts. A ticked key's line is
                removed wherever it is on the scope's hosts, except on a host another scope still set to keys reaches. The
                break-glass key is never removed.
              </Para>
              {keys.loading ? (
                <InlineLoading what="the agency's keys" />
              ) : retirable.length === 0 ? (
                <Para tone="muted">The agency holds no key with a public key.</Para>
              ) : (
                retirable.map((k) => (
                  <label key={k.id} style={{ fontSize: c.fontSm, display: "flex", gap: 6, alignItems: "center" }}>
                    <input
                      type="checkbox"
                      checked={retire.includes(k.label ?? "")}
                      onChange={(e) =>
                        setRetire((rs) => (e.target.checked ? [...rs, k.label ?? ""] : rs.filter((x) => x !== k.label)))
                      }
                    />
                    {k.label} <Mono>{k.fingerprint}</Mono>
                  </label>
                ))
              )}
            </div>
            <label style={{ fontSize: c.fontSm, display: "flex", gap: 8, alignItems: "flex-start", color: c.warning, lineHeight: 1.6 }}>
              <input type="checkbox" checked={understood} onChange={(e) => setUnderstood(e.target.checked)} style={{ marginTop: 4 }} />
              <span>
                Retired as far as the files show: Retire reads back every file sshd reads for each login, but not keys from an
                AuthorizedKeysCommand, a Match block for other addresses, or configuration management that puts a line back.
                Try each retired key once from outside Cronomicon and expect it refused. A key no other scope's job or host record
                uses is revoked for every runner.
              </span>
            </label>
          </>
        )}
      </div>
    </Modal>
  );
}

function SwitchDialog({
  scopeId,
  to,
  retiredKeys,
  onClose,
  onDone,
}: {
  scopeId: string;
  to: "certificate" | "key";
  retiredKeys: RetiredKey[];
  onClose: () => void;
  onDone: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<ReactNode>(null);

  async function go() {
    setBusy(true);
    setErr(null);
    const { error } = await api.PUT("/scopes/{scopeId}/ssh-auth", {
      params: { path: { scopeId }, header: csrfHeader },
      body: { sshAuth: to },
    });
    setBusy(false);
    if (error) {
      const parts = errParts(error);
      setErr(
        <>
          {errMsg(error)}
          {parts.items.length > 0 && (
            <ul style={{ margin: "4px 0 0", paddingLeft: 18 }}>
              {parts.items.map((i) => (
                <li key={i}>{i}</li>
              ))}
            </ul>
          )}
        </>,
      );
      return;
    }
    onDone();
  }

  const message =
    to === "certificate" ? (
      <>
        Every run of this scope logs in with a certificate the agency's CA signs for it, and no SSH key is handed to its runs.
        Jobs that bind a key keep working with certificates; the key is no longer delivered. Hosts added later are set up with
        Prepare new hosts.
      </>
    ) : (
      <>
        Runs log in with keys again; a run already started keeps renewing its certificate. The scope's list of retired keys is
        cleared.
        {retiredKeys.some((k) => k.revoked) &&
          ` Retire revoked ${retiredKeys
            .filter((k) => k.revoked)
            .map((k) => k.credentialLabel || k.fingerprint)
            .join(", ")} (nothing else used ${byCount(retiredKeys.filter((k) => k.revoked).length, "it", "them")}): a revoked key reaches no runner, so assign or replace it before the scope's key runs work.`}
      </>
    );

  return (
    <>
      <ConfirmDialog
        title={to === "certificate" ? "Switch this scope to certificates?" : "Switch this scope back to keys?"}
        message={
          <>
            {message}
            {err && <div style={{ color: c.danger, marginTop: 8 }}>{err}</div>}
          </>
        }
        confirmLabel={to === "certificate" ? "Switch to certificates" : "Switch back to keys"}
        danger={to === "key"}
        busy={busy}
        onConfirm={go}
        onCancel={onClose}
      />
    </>
  );
}

/** Stops the scope's waiting or running setup run (2.5.9 FOa): a setup run has no job, so the job's Stop never reached it. */
function StopSetupRunDialog({
  scopeId,
  run,
  onClose,
  onStopped,
}: {
  scopeId: string;
  run: ActiveSetupRun;
  onClose: () => void;
  onStopped: (text: ReactNode) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const running = run.status === "running";
  async function go() {
    setBusy(true);
    setErr(null);
    const { error } = await api.POST("/scopes/{scopeId}/setup-runs/{traceId}/stop", {
      params: { path: { scopeId, traceId: run.traceId }, header: csrfHeader },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    onStopped(
      <Para tone="success">
        Stopped {setupActionWords(run.action)}.
        {running && " Hosts it had not reported for are marked as possibly out of date: run Test the hosts, or the setup again."}
      </Para>,
    );
  }
  return (
    <ConfirmDialog
      title="Stop this setup run?"
      message={
        <>
          {running
            ? `${setupActionWords(run.action)} is running${run.runnerName ? ` on ${run.runnerName}` : ""}: its runner is told to stop it, and a host it was changing may be left part-way. What it reports before it stops is still read; the hosts it does not report for are marked as possibly out of date.`
            : `${setupActionWords(run.action)} is waiting for a runner and has touched no host. Stopping it frees the scope for another setup run.`}
          {err && <div style={{ color: c.danger, marginTop: 8 }}>{err}</div>}
        </>
      }
      confirmLabel="Stop the setup run"
      danger
      busy={busy}
      onConfirm={go}
      onCancel={onClose}
    />
  );
}

/** A certificate test of the scope's hosts by one agent (SC-14): every host, each login the runner is granted there. */
function ReadinessTestDialog({
  scopeName,
  slot,
  agents,
  onClose,
  onAsked,
}: {
  scopeName: string;
  slot: "active" | "next";
  agents: Runner[];
  onClose: () => void;
  onAsked: (text: ReactNode) => void;
}) {
  const [runner, setRunner] = useState(agents.length === 1 ? agents[0].id ?? "" : "");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  async function ask() {
    setBusy(true);
    setErr(null);
    const { error } = await api.POST("/runners/{runnerId}/connection-tests", {
      params: { path: { runnerId: runner }, header: csrfHeader },
      body: { auth: "certificate", scope: scopeName, slot },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    onAsked(
      <Para tone="success">
        Asked. The agent hears of it on its next poll, up to a minute away; press Refresh once it has answered.
      </Para>,
    );
  }

  return (
    <Modal
      title={`Test the hosts of ${scopeName} with the ${slot} CA`}
      onClose={onClose}
      footer={
        <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
          {err && <Para tone="danger">{err}</Para>}
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            <Btn onClick={onClose} disabled={busy}>
              Cancel
            </Btn>
            <Btn primary onClick={ask} disabled={busy || !runner}>
              {busy ? "Asking…" : "Test"}
            </Btn>
          </div>
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        <Para>
          The agent logs in to each host of the scope with a certificate the {slot} CA signs, for each login it is granted here,
          and runs nothing. What it finds is the readiness table.
        </Para>
        {agents.length === 0 ? (
          <Para tone="warning">
            No agent of the scope's agency declares the ssh-certificates feature{" "}
            {"(a 2.5.8 agent does)"}, or none the scope is bound to: upgrade one, and give it a grant on Runners.
          </Para>
        ) : (
          <label style={{ fontSize: c.fontSm, display: "flex", flexDirection: "column", gap: 4 }}>
            The agent
            <select aria-label="The agent to test with" value={runner} onChange={(e) => setRunner(e.target.value)} style={{ ...inputStyle(), maxWidth: 320 }}>
              <option value="">Choose an agent…</option>
              {agents.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </select>
          </label>
        )}
        <Para tone="muted">An agent with no grant on the scope is refused, saying so.</Para>
      </div>
    </Modal>
  );
}
