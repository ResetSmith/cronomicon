import { useEffect, useState, type ReactNode } from "react";
import { api } from "../../api/client";
import type { components } from "../../api/schema";
import { GLOBAL_AGENCY, agenciesFor, useMyAccess } from "../../api/access";
import { useAgencyOptional } from "../../agency";
import { useGet } from "../../hooks";
import { c } from "../../theme";
import { ConfirmDialog, CopyButton, Disclosure, InlineLoading, Modal } from "../../components/ui";
import { useSectionOpen } from "../../components/sectionChoices";
import { Btn, Card, csrfHeader, errMsg, inputStyle, lblStyle } from "./ui";
import { agencyLabel } from "../../globalName";
import { count } from "../../utils/words";

// Settings → SSH certificates (2.5.8 SC6a): the agency in use's issuers and
// CAs, the maximum validity, rotation (a next CA, the switch, a return, a
// drop), the emergency retirement, and the two files its hosts read. Every
// decision the page states is the plan's (SC-3 to SC-6, SC-16; "Answers" rows
// 28 and 29): say it here the way the server and the manual say it.

type State = components["schemas"]["AgencySSHCAState"];
type Issuer = components["schemas"]["SSHIssuer"];
type CA = components["schemas"]["SSHCA"];
type IssuerTest = components["schemas"]["SSHIssuerTest"];
type Scope = components["schemas"]["Scope"];

/** An error's `code`, when the server sent one. */
function errCode(error: unknown): string {
  if (error && typeof error === "object" && "code" in error) {
    const code = (error as { code?: unknown }).code;
    if (typeof code === "string") return code;
  }
  return "";
}

/** The findings of a 422 `issuer_test_failed`. */
function errFindings(error: unknown): string[] {
  if (error && typeof error === "object" && "findings" in error) {
    const f = (error as { findings?: unknown }).findings;
    if (Array.isArray(f)) return f.filter((x): x is string => typeof x === "string");
  }
  return [];
}

/** "1 hour", "90 minutes", "1 day". */
export function fmtValidity(seconds: number): string {
  if (seconds % 3600 === 0) {
    const h = seconds / 3600;
    return count(h, "hour");
  }
  const m = Math.round(seconds / 60);
  return count(m, "minute");
}

const ALGORITHM_WORDS: Record<string, string> = {
  ed25519: "ed25519 — the default. Every host from OpenSSH 6.5 trusts it; a host in FIPS mode does not.",
  "ecdsa-p256": "ECDSA P-256 — for hosts in FIPS mode and for old targets (OpenSSH 5.7 and later, and vendors' backports such as RHEL 6's).",
  "rsa-3072": "RSA 3072 — for a policy that requires RSA. It reaches no host that ed25519 or ECDSA does not, and signs with SHA-2 only.",
  "rsa-4096": "RSA 4096 — for a policy that requires RSA. It reaches no host that ed25519 or ECDSA does not, and signs with SHA-2 only.",
};

const ISSUER_WORDS: Record<string, string> = { builtin: "Cronomicon-managed CA", hashicorp: "Vault / OpenBao" };

const STANDBY_WARNING =
  "A Cronomicon-managed next CA is stored beside the active one, in the same database under the same key: if the active " +
  "CA leaks through Cronomicon (its database with its key, a stolen backup with the key file), this one leaks with it. " +
  "A standby that survives that is a Vault / OpenBao issuer, whose key never leaves the store.";

const ORDER_WORDS =
  "The order matters: an EL9 sshd in FIPS mode stops at the first line it cannot load and then refuses every certificate, " +
  "so ed25519 lines come last, and a host in FIPS mode should get no ed25519 line at all.";

function Para({ children, tone }: { children: ReactNode; tone?: "muted" | "warning" | "danger" }) {
  const color = tone === "warning" ? c.warning : tone === "danger" ? c.danger : tone === "muted" ? c.textMuted : c.textSec;
  return <div style={{ fontSize: tone === "muted" ? c.fontXs : c.fontSm, color, lineHeight: 1.6 }}>{children}</div>;
}

function Mono({ children }: { children: ReactNode }) {
  return <span style={{ fontFamily: c.mono, fontVariantNumeric: "tabular-nums", fontSize: c.fontXs, wordBreak: "break-all" }}>{children}</span>;
}

function Findings({ findings }: { findings: string[] }) {
  if (findings.length === 0) return null;
  return (
    <ul style={{ margin: "4px 0 0", paddingLeft: 18, fontSize: c.fontSm, color: c.danger, lineHeight: 1.6 }}>
      {findings.map((f) => (
        <li key={f}>{f}</li>
      ))}
    </ul>
  );
}

/** The agency in use's SSH certificate settings. */
export function SshCertificatesSection({ isGlobal }: { isGlobal: boolean }) {
  const ag = useAgencyOptional();
  const access = useMyAccess();
  const mine = agenciesFor(access ?? null, "configureApp");
  const agency = ag?.agency ?? (mine.length === 1 ? mine[0].id : "");
  const agencyName = ag?.agencyName ?? agencyLabel(agency, mine.find((a) => a.id === agency)?.name);
  const known = isGlobal || access != null;
  const why =
    !known || !agency || isGlobal || mine.some((a) => a.id === agency) ? "" : `Only ${agencyName}'s administrators can change its SSH certificates.`;

  const [bump, setBump] = useState(0);
  const q = useGet<State>(
    () =>
      agency && agency !== GLOBAL_AGENCY
        ? api.GET("/agencies/{agencyId}/ssh-ca", { params: { path: { agencyId: agency } } })
        : Promise.resolve({ data: undefined }),
    [agency, bump],
  );
  const reload = () => setBump((b) => b + 1);

  if (!agency || agency === GLOBAL_AGENCY) {
    return (
      <Card title="SSH certificates">
        <Para>
          Each agency has its own certificate authority. Switch to an agency to see or change it; the built-in administration
          agency runs nothing, so it has none.
        </Para>
      </Card>
    );
  }
  if (q.loading && !q.data) return <InlineLoading what="SSH certificates" />;
  // The read is configureApp on the agency: a reader without it is told why,
  // not shown the raw refusal (the review of SC6, finding 8).
  if (q.error || !q.data) return <Card title="SSH certificates"><Para tone={why ? "muted" : "danger"}>{why || q.error || "Not available."}</Para></Card>;

  const st = q.data;
  const active = (st.issuers ?? []).find((i) => i.slot === "active");
  const next = (st.issuers ?? []).find((i) => i.slot === "next");
  const cas = st.cas ?? [];
  const caOf = (id?: string) => cas.find((ca) => ca.id === id);
  // SC-18: off for the installation, an agency's FIRST issuer is refused
  // (409 ssh_certificates_off); a next one is not.
  const firstWhy =
    why || (st.enabled === false ? "SSH certificates are off for this installation: a global administrator turns them on in Settings → General" : "");

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <Card title="SSH certificates">
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          <Para>
            With certificates, a run logs in with a key made for that run alone and signed by {agencyName}'s certificate authority
            (CA); hosts trust the CA, not the runners' keys. A scope moves to certificates on Scopes once each of its hosts is ready.
          </Para>
          {st.enabled === false && (
            <div role="note">
              <Para tone="warning">
                SSH certificates are off for this installation: nothing is signed for anyone to use, and an agency cannot make
                its first issuer. A global administrator turns them on in Settings → General.
              </Para>
            </div>
          )}
          {!active && (
            <Para>
              {agencyName} has no issuer, so certificates are off for it. Make one below: a CA Cronomicon keeps, or the agency's
              own Vault / OpenBao.
            </Para>
          )}
          {why && <Para tone="muted">{why}</Para>}
        </div>
      </Card>

      <Card title="Issuers" info={active ? ROTATION_INFO : undefined}>
        <div style={{ display: "flex", flexDirection: "column", gap: 14 }}>
          <SlotSummary label="Active" issuer={active} ca={caOf(active?.caId)} />
          {active && <SlotSummary label="Next" issuer={next} ca={caOf(next?.caId)} />}
          {active && <NextSlot state={st} next={next} agency={agency} agencyName={agencyName} why={why} onDone={reload} />}
          {!active && <NewIssuer slot="active" state={st} agency={agency} agencyName={agencyName} why={firstWhy} onDone={reload} />}
        </div>
      </Card>

      <MaxValidityCard state={st} agency={agency} why={why} onDone={reload} />

      {/* 2.7.0: hidden while the agency has never had a CA (state A); after
          an emergency retirement (no active issuer, CAs listed) both stay,
          since CA keys holds the step still left to do. */}
      {cas.length > 0 && (
        <CAsCard state={st} agency={agency} agencyName={agencyName} hasNext={!!next} nextCA={caOf(next?.caId)} why={why} onDone={reload} />
      )}

      {cas.length > 0 && <PublishedFilesCard agency={agency} />}
    </div>
  );
}

function SlotSummary({ label, issuer, ca }: { label: string; issuer?: Issuer; ca?: CA }) {
  return (
    <div style={{ display: "grid", gridTemplateColumns: "90px 1fr", gap: 8, fontSize: c.fontSm }}>
      <div style={{ fontWeight: 600 }}>{label}</div>
      {issuer ? (
        <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
          <div>
            {ISSUER_WORDS[issuer.issuer ?? ""] ?? issuer.issuer}
            {issuer.issuer === "hashicorp" && (
              <span style={{ color: c.textSec }}>
                {" "}
                — mount <Mono>{issuer.settings?.mount}</Mono>, role <Mono>{issuer.settings?.role}</Mono>
              </span>
            )}
          </div>
          {ca && (
            <div style={{ color: c.textSec }}>
              {ca.algorithm} · <Mono>{ca.fingerprint}</Mono>
            </div>
          )}
        </div>
      ) : (
        <div style={{ color: c.textMuted }}>None</div>
      )}
    </div>
  );
}

/** A new issuer in a slot: a Cronomicon-managed CA, or the agency's Vault / OpenBao. */
function NewIssuer({
  slot,
  state,
  agency,
  agencyName,
  why,
  onDone,
}: {
  slot: "active" | "next";
  state: State;
  agency: string;
  agencyName: string;
  why: string;
  onDone: () => void;
}) {
  const [kind, setKind] = useState<"builtin" | "hashicorp">(state.ownHashicorpStore ? "hashicorp" : "builtin");
  const name = `new-issuer-${slot}`;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 10, borderTop: `1px solid ${c.border}`, paddingTop: 12 }}>
      <div role="radiogroup" aria-label={`The ${slot} issuer`} style={{ display: "flex", gap: 16, fontSize: c.fontSm }}>
        <label style={{ display: "flex", gap: 6, alignItems: "center" }}>
          <input type="radio" name={name} checked={kind === "builtin"} onChange={() => setKind("builtin")} />
          A CA Cronomicon keeps
        </label>
        <label style={{ display: "flex", gap: 6, alignItems: "center" }}>
          <input type="radio" name={name} checked={kind === "hashicorp"} onChange={() => setKind("hashicorp")} />
          {agencyName}'s Vault / OpenBao
        </label>
      </div>
      {kind === "builtin" ? (
        <BuiltinForm slot={slot} state={state} agency={agency} agencyName={agencyName} why={why} onDone={onDone} />
      ) : (
        <StoreForm slot={slot} state={state} agency={agency} why={why} onDone={onDone} />
      )}
    </div>
  );
}

function BuiltinForm({
  slot,
  state,
  agency,
  agencyName,
  why,
  onDone,
}: {
  slot: "active" | "next";
  state: State;
  agency: string;
  agencyName: string;
  why: string;
  onDone: () => void;
}) {
  const algorithms = state.builtinAlgorithms?.length ? state.builtinAlgorithms : ["ed25519", "ecdsa-p256", "rsa-3072", "rsa-4096"];
  const [algorithm, setAlgorithm] = useState(algorithms[0]);
  const [ack, setAck] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const needsAck = !state.backupsEncrypted;

  async function make() {
    setBusy(true);
    setErr(null);
    const { error } = await api.POST("/agencies/{agencyId}/ssh-ca/builtin", {
      params: { path: { agencyId: agency }, header: csrfHeader },
      body: { slot, algorithm: algorithm as "ed25519", acknowledgeCustody: needsAck ? ack : undefined },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    onDone();
  }

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
      <Para>
        Its private key is made and kept in Cronomicon, sealed, and is never shown or exported.
        {state.ownHashicorpStore &&
          ` ${agencyName} has its own Vault / OpenBao: an issuer there keeps the key out of Cronomicon altogether, which is recommended.`}
      </Para>
      <label style={{ ...lblStyle(), display: "flex", flexDirection: "column", gap: 4 }}>
        Algorithm
        <select value={algorithm} onChange={(e) => setAlgorithm(e.target.value)} style={{ ...inputStyle(), maxWidth: 260 }}>
          {algorithms.map((a) => (
            <option key={a} value={a}>
              {a}
            </option>
          ))}
        </select>
      </label>
      <Para tone="muted">{ALGORITHM_WORDS[algorithm] ?? ""}</Para>
      {slot === "next" && <Para tone="warning">{STANDBY_WARNING}</Para>}
      {needsAck && (
        <label style={{ display: "flex", gap: 8, alignItems: "flex-start", fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6 }}>
          <input type="checkbox" checked={ack} onChange={(e) => setAck(e.target.checked)} style={{ marginTop: 4 }} />
          <span>
            Backups are not encrypted. The CA's key is sealed under the installation's key (KEK), so a backup alone does not
            open it, but a backup and the KEK together sign as {agencyName} on every host that trusts this CA, and backups are
            kept longer and in more places than the database. I understand.
          </span>
        </label>
      )}
      <div>
        <Btn primary onClick={make} disabled={busy || !!why || (needsAck && !ack)} title={why || undefined}>
          {busy ? "Making…" : slot === "active" ? "Make the CA" : "Make the next CA"}
        </Btn>
      </div>
      {err && <Para tone="danger">{err}</Para>}
    </div>
  );
}

function StoreForm({
  slot,
  state,
  agency,
  why,
  onDone,
}: {
  slot: "active" | "next";
  state: State;
  agency: string;
  why: string;
  onDone: () => void;
}) {
  const [mount, setMount] = useState("");
  const [role, setRole] = useState("");
  const [principal, setPrincipal] = useState("");
  const [test, setTest] = useState<IssuerTest | null>(null);
  const [replaceCA, setReplaceCA] = useState(false);
  const [reinstate, setReinstate] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [findings, setFindings] = useState<string[]>([]);
  // A change of field invalidates what Test signing found.
  useEffect(() => {
    setTest(null);
    setFindings([]);
    setReplaceCA(false);
    setReinstate(false);
  }, [mount, role, principal]);

  if (!state.ownHashicorpStore) {
    return (
      <Para>
        The Vault / OpenBao issuer needs the agency's own HashiCorp Vault / OpenBao connection (Settings → Secret store). An
        agency on the installation's store, or on another kind of store, uses a CA Cronomicon keeps.
      </Para>
    );
  }
  const input = { slot, mount: mount.trim(), role: role.trim(), principal: principal.trim() };
  const ready = !!(input.mount && input.role && input.principal);

  async function runTest() {
    setBusy(true);
    setErr(null);
    const { data, error } = await api.POST("/agencies/{agencyId}/ssh-ca/store/test", {
      params: { path: { agencyId: agency }, header: csrfHeader },
      body: input,
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setTest(data ?? null);
    setFindings(data?.findings ?? []);
  }

  async function save() {
    setBusy(true);
    setErr(null);
    const { error } = await api.PUT("/agencies/{agencyId}/ssh-ca/store", {
      params: { path: { agencyId: agency }, header: csrfHeader },
      body: { ...input, replaceCA: replaceCA || undefined, reinstateWipedCA: reinstate || undefined },
    });
    setBusy(false);
    if (error) {
      const code = errCode(error);
      if (code === "issuer_test_failed") {
        setFindings(errFindings(error));
        return;
      }
      if (code === "ssh_ca_change_unconfirmed") setTest((t) => ({ ...(t ?? {}), replacesCA: true }));
      if (code === "ssh_ca_wiped_unconfirmed") setTest((t) => ({ ...(t ?? {}), reinstatesWipedCA: true }));
      setErr(errMsg(error));
      return;
    }
    onDone();
  }

  const needsReplace = !!test?.replacesCA && !replaceCA;
  const needsReinstate = !!test?.reinstatesWipedCA && !reinstate;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
      <Para>
        The CA stays in the store and the store signs; Cronomicon records the CA's public key and checks every certificate
        against it. The algorithm is the CA's own, read from it (a CA made without a key type is RSA 4096).
        {slot === "next" && " The next CA is always a second mount, beside the active one's."}
      </Para>
      <div style={{ display: "flex", gap: 12, flexWrap: "wrap" }}>
        <label style={{ ...lblStyle(), display: "flex", flexDirection: "column", gap: 4 }}>
          Mount
          <input value={mount} onChange={(e) => setMount(e.target.value)} placeholder="ssh-agency" style={{ ...inputStyle(), width: 180 }} />
        </label>
        <label style={{ ...lblStyle(), display: "flex", flexDirection: "column", gap: 4 }}>
          Role
          <input value={role} onChange={(e) => setRole(e.target.value)} style={{ ...inputStyle(), width: 180 }} />
        </label>
        <label style={{ ...lblStyle(), display: "flex", flexDirection: "column", gap: 4 }}>
          Login to test with
          <input value={principal} onChange={(e) => setPrincipal(e.target.value)} placeholder="deploy" style={{ ...inputStyle(), width: 160 }} />
        </label>
      </div>
      <Para tone="muted">
        Test signing asks for a certificate for this login, for the agency's maximum validity, as a shell run, as an Ansible
        run and as a runner with source addresses would, and throws all three away. Name a login the role allows and the agency uses on every host; raising the maximum
        later tests each Vault / OpenBao slot again with a login.
      </Para>
      {test && (
        <div style={{ display: "flex", flexDirection: "column", gap: 4, fontSize: c.fontSm }}>
          {test.ok ? (
            <div style={{ color: c.success, fontWeight: 600 }}>Test signing passed.</div>
          ) : (
            <div style={{ color: c.danger, fontWeight: 600 }}>Test signing found what would fail a run:</div>
          )}
          {test.fingerprint && (
            <div style={{ color: c.textSec }}>
              The store's CA: {test.algorithm} · <Mono>{test.fingerprint}</Mono>
              {test.perRunKey && ` · a run's key: ${test.perRunKey}`}
            </div>
          )}
        </div>
      )}
      <Findings findings={findings} />
      {test?.replacesCA && (
        <label style={{ display: "flex", gap: 8, alignItems: "flex-start", fontSize: c.fontSm, color: c.warning, lineHeight: 1.6 }}>
          <input type="checkbox" checked={replaceCA} onChange={(e) => setReplaceCA(e.target.checked)} style={{ marginTop: 4 }} />
          <span>
            This slot records another CA. Hosts that trust only the recorded CA will refuse every certificate this one signs; the
            way that keeps runs working is a next CA and a switch. Record this CA in its place anyway.
          </span>
        </label>
      )}
      {test?.reinstatesWipedCA && (
        <label style={{ display: "flex", gap: 8, alignItems: "flex-start", fontSize: c.fontSm, color: c.warning, lineHeight: 1.6 }}>
          <input type="checkbox" checked={reinstate} onChange={(e) => setReinstate(e.target.checked)} style={{ marginTop: 4 }} />
          <span>
            This CA was retired and wiped (in an emergency, or after its 30 days), and saving it makes the hosts trust it again.
            If it was retired because it was believed compromised, make a new CA in the store instead. Trust it again.
          </span>
        </label>
      )}
      <div style={{ display: "flex", gap: 8 }}>
        <Btn onClick={runTest} disabled={busy || !ready || !!why} title={why || undefined}>
          {busy && !test ? "Testing…" : "Test signing"}
        </Btn>
        <Btn
          primary
          onClick={save}
          disabled={busy || !ready || !test?.ok || needsReplace || needsReinstate || !!why}
          title={why || (!test?.ok ? "Test signing must pass first" : undefined)}
        >
          {slot === "active" ? "Save the issuer" : "Save the next issuer"}
        </Btn>
      </div>
      {err && <Para tone="danger">{err}</Para>}
    </div>
  );
}

function MaxValidityCard({ state, agency, why, onDone }: { state: State; agency: string; why: string; onDone: () => void }) {
  const current = state.maxValiditySeconds ?? state.nextIssuerMaxValiditySeconds ?? 3600;
  const [min, max] = state.maxValidityBoundsSec?.length === 2 ? state.maxValidityBoundsSec : [300, 86400];
  const [minutes, setMinutes] = useState(String(current / 60));
  const [principal, setPrincipal] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [findings, setFindings] = useState<string[]>([]);
  useEffect(() => setMinutes(String(current / 60)), [current]);

  const seconds = Math.round(Number(minutes) * 60);
  const valid = Number.isFinite(seconds) && seconds >= min && seconds <= max;
  const noIssuer = state.maxValiditySeconds == null;
  const storeSlots = (state.issuers ?? []).some((i) => i.issuer === "hashicorp");
  const needsPrincipal = !noIssuer && storeSlots && seconds > current;

  async function save() {
    setBusy(true);
    setErr(null);
    setFindings([]);
    const { error } = await api.PUT("/agencies/{agencyId}/ssh-ca/max-validity", {
      params: { path: { agencyId: agency }, header: csrfHeader },
      body: { seconds, principal: principal.trim() || undefined },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      setFindings(errFindings(error));
      return;
    }
    onDone();
  }

  return (
    <Card
      title="Maximum validity"
      info={
        <>
          A run asks for its own length up to this, and a run longer than it renews its certificate. A shorter maximum narrows what
          a leaked certificate gives; a revoke takes effect only where the revoked-keys file has reached the hosts.
        </>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        <Para>
          The longest a certificate lasts: {fmtValidity(current)} {noIssuer ? "for the agency's next issuer" : "now"}.
        </Para>
        {noIssuer && (
          <Para tone="muted">
            The agency has no issuer: this is what its next one starts from (after an emergency retirement, the retired
            issuer's maximum until changed).
          </Para>
        )}
        <div style={{ display: "flex", gap: 12, alignItems: "flex-end", flexWrap: "wrap" }}>
          <label style={{ ...lblStyle(), display: "flex", flexDirection: "column", gap: 4 }}>
            Minutes ({min / 60} to {max / 60})
            <input
              type="number"
              min={min / 60}
              max={max / 60}
              value={minutes}
              onChange={(e) => setMinutes(e.target.value)}
              style={{ ...inputStyle(), width: 100 }}
            />
          </label>
          {needsPrincipal && (
            <label style={{ ...lblStyle(), display: "flex", flexDirection: "column", gap: 4 }}>
              Login to test with
              <input value={principal} onChange={(e) => setPrincipal(e.target.value)} placeholder="deploy" style={{ ...inputStyle(), width: 160 }} />
            </label>
          )}
          <Btn
            primary
            onClick={save}
            disabled={busy || !valid || seconds === current || (needsPrincipal && !principal.trim()) || !!why}
            title={why || undefined}
          >
            {busy ? "Saving…" : "Save the maximum"}
          </Btn>
        </div>
        {needsPrincipal && (
          <Para tone="muted">
            Raising it tests each Vault / OpenBao issuer again at the new maximum: a role whose max_ttl is below it refuses the
            change.
          </Para>
        )}
        {err && <Para tone="danger">{err}</Para>}
        <Findings findings={findings} />
      </div>
    </Card>
  );
}

const ROTATION_INFO = (
  <>
    A rotation, and a change of issuer, are one procedure: a next CA beside the active one; its line put on each certificate
    scope's hosts (Scopes → the scope → Prepare hosts → Publish the next CA) and tested there; then the switch. Until the switch,
    runs are signed by the active CA. The switch makes the next CA active; the CA that was active is retired: its line stays on
    the hosts, and a Cronomicon-managed key is kept sealed for 30 days so the switch can be rolled back (Return, under CA keys).
    A CA retired before is wiped then.
  </>
);

/** The Next slot's controls (2.7.0: what the Rotation card held): Switch and Drop, or a next CA to add. */
function NextSlot({
  state,
  next,
  agency,
  agencyName,
  why,
  onDone,
}: {
  state: State;
  next?: Issuer;
  agency: string;
  agencyName: string;
  why: string;
  onDone: () => void;
}) {
  const [confirm, setConfirm] = useState<"switch" | "drop" | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);

  async function act() {
    setBusy(true);
    setErr(null);
    const { error } =
      confirm === "switch"
        ? await api.POST("/agencies/{agencyId}/ssh-ca/switch", { params: { path: { agencyId: agency }, header: csrfHeader } })
        : await api.DELETE("/agencies/{agencyId}/ssh-ca/next", { params: { path: { agencyId: agency }, header: csrfHeader } });
    setBusy(false);
    setConfirm(null);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    onDone();
  }

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 10, marginLeft: 98 }}>
        {next ? (
          <>
            <div style={{ display: "flex", gap: 8 }}>
              <Btn primary onClick={() => setConfirm("switch")} disabled={busy || !!why} title={why || undefined}>
                Switch to the next CA
              </Btn>
              <Btn dangerQuiet onClick={() => setConfirm("drop")} disabled={busy || !!why} title={why || undefined}>
                Drop the next CA
              </Btn>
            </div>
          </>
        ) : !adding ? (
          <div>
            <Btn small onClick={() => setAdding(true)} disabled={!!why} title={why || undefined}>
              Add a next CA…
            </Btn>
          </div>
        ) : (
          <>
            <Para tone="muted">
              A next CA held outside Cronomicon (a Vault / OpenBao issuer) is also a standby: if the active CA must be retired
              in an emergency, the agency switches to it first and keeps its scopes reachable.
            </Para>
            <NewIssuer slot="next" state={state} agency={agency} agencyName={agencyName} why={why} onDone={onDone} />
            <div>
              <Btn small onClick={() => setAdding(false)}>
                Cancel
              </Btn>
            </div>
          </>
        )}
        {err && <Para tone="danger">{err}</Para>}
      {confirm && (
        <ConfirmDialog
          title={confirm === "switch" ? "Switch to the next CA?" : "Drop the next CA?"}
          message={
            confirm === "switch"
              ? "Runs are signed by the next CA from now on. Hosts that do not trust it yet refuse them: check each certificate scope's readiness with the next CA first."
              : "The next issuer goes and its CA is retired, as any retired CA is: hosts keep trusting its line, and setup runs keep writing it, until it is wiped (30 days, or the next switch). A Cronomicon-managed one may come back within that time (Return)."
          }
          confirmLabel={confirm === "switch" ? "Switch" : "Drop"}
          danger={confirm === "drop"}
          busy={busy}
          onConfirm={act}
          onCancel={() => setConfirm(null)}
        />
      )}
    </div>
  );
}

function CAsCard({
  state,
  agency,
  agencyName,
  hasNext,
  nextCA,
  why,
  onDone,
}: {
  state: State;
  agency: string;
  agencyName: string;
  hasNext: boolean;
  nextCA?: CA;
  why: string;
  onDone: () => void;
}) {
  const order: Record<string, number> = { active: 0, next: 1, retired: 2 };
  const cas = [...(state.cas ?? [])].sort((a, b) => (order[a.state ?? ""] ?? 3) - (order[b.state ?? ""] ?? 3));
  const [retiring, setRetiring] = useState<CA | null>(null);
  // SC7e: after an emergency retirement, the step that is still the
  // administrator's, said where they are.
  const [retired, setRetired] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  async function returnCA(ca: CA) {
    setBusy(true);
    setErr(null);
    const { error } = await api.POST("/agencies/{agencyId}/ssh-ca/cas/{caId}/return", {
      params: { path: { agencyId: agency, caId: ca.id ?? "" }, header: csrfHeader },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    onDone();
  }

  return (
    <Card
      title="CA keys"
      info={
        <>
          Every CA {agencyName}'s hosts may trust. A retired CA's line stays on the hosts until it is wiped (30 days, or the next
          switch), and setup runs then remove it.
        </>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        {cas.length === 0 ? (
          <Para tone="muted">None yet.</Para>
        ) : (
          <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
            {cas.map((ca) => {
              const wiped = !!ca.keyWipedAt;
              const returnable = ca.state === "retired" && !wiped && ca.issuer === "builtin" && !hasNext;
              const retireBlocked = ca.state === "active" && hasNext;
              return (
                <div
                  key={ca.id}
                  data-testid={`ca-${ca.fingerprint}`}
                  style={{ display: "flex", gap: 12, alignItems: "center", flexWrap: "wrap", borderTop: `1px solid ${c.border}`, paddingTop: 8 }}
                >
                  <div style={{ minWidth: 72, fontSize: c.fontSm, fontWeight: 600 }}>{wiped ? "wiped" : ca.state}</div>
                  <div style={{ flex: 1, minWidth: 220, fontSize: c.fontSm, color: c.textSec }}>
                    {ISSUER_WORDS[ca.issuer ?? ""] ?? ca.issuer} · {ca.algorithm} · <Mono>{ca.fingerprint}</Mono>
                  </div>
                  {returnable && (
                    <Btn small onClick={() => returnCA(ca)} disabled={busy || !!why} title={why || "Back in the next slot; the switch then makes it active again"}>
                      Return
                    </Btn>
                  )}
                  {!wiped && (
                    <Btn
                      small
                      dangerQuiet
                      onClick={() => setRetiring(ca)}
                      disabled={busy || !!why || retireBlocked}
                      title={why || (retireBlocked ? "Switch to the next CA first, then retire this one" : undefined)}
                    >
                      Retire in an emergency
                    </Btn>
                  )}
                </div>
              );
            })}
          </div>
        )}
        {hasNext && (
          <Para tone="muted">
            To retire the active CA in an emergency while a next CA is ready, switch to the next CA first, then retire this one:
            the scopes whose hosts trust the next CA stay reachable.
            {nextCA?.issuer === "builtin" && ` ${STANDBY_WARNING}`}
          </Para>
        )}
        {retired && (
          <div role="status">
            <Para tone="warning">
              Retired {retired}. Hosts still trust its line until it is removed: on Scopes, run{" "}
              <strong>Remove retired CAs from the hosts</strong> on each scope whose hosts trust it. Retire does not remove it.
            </Para>
          </div>
        )}
        {err && <Para tone="danger">{err}</Para>}
      </div>
      {retiring && (
        <EmergencyRetireDialog
          ca={retiring}
          agency={agency}
          agencyName={agencyName}
          leavesNoIssuer={retiring.state === "active"}
          otherBuiltin={(state.cas ?? []).some((o) => o.id !== retiring.id && o.issuer === "builtin" && !o.keyWipedAt)}
          onClose={() => setRetiring(null)}
          onDone={() => {
            setRetiring(null);
            setRetired(retiring.fingerprint ?? "");
            onDone();
          }}
        />
      )}
    </Card>
  );
}

/** "Answers" rows 20 and 29: what an emergency retirement does, what it cuts off, and what to do by how the CA leaked. */
function EmergencyRetireDialog({
  ca,
  agency,
  agencyName,
  leavesNoIssuer,
  otherBuiltin,
  onClose,
  onDone,
}: {
  ca: CA;
  agency: string;
  agencyName: string;
  leavesNoIssuer: boolean;
  otherBuiltin: boolean;
  onClose: () => void;
  onDone: () => void;
}) {
  const scopes = useGet<Scope[]>(() => api.GET("/scopes"), []);
  const certScopes = (Array.isArray(scopes.data) ? scopes.data : [])
    .filter((s) => s.sshAuth === "certificate" && s.agencies?.[0]?.id === agency)
    .map((s) => s.scope ?? "");
  const [understood, setUnderstood] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  async function retire() {
    setBusy(true);
    setErr(null);
    const { error } = await api.POST("/agencies/{agencyId}/ssh-ca/cas/{caId}/emergency-retire", {
      params: { path: { agencyId: agency, caId: ca.id ?? "" }, header: csrfHeader },
      body: { confirm: true },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    onDone();
  }

  return (
    <Modal
      title="Retire this CA in an emergency?"
      onClose={onClose}
      footer={
        <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
          {err && <Para tone="danger">{err}</Para>}
          <div style={{ display: "flex", justifyContent: "flex-end", gap: 8 }}>
            <Btn onClick={onClose} disabled={busy}>
              Cancel
            </Btn>
            <Btn danger onClick={retire} disabled={busy || !understood}>
              {busy ? "Working…" : "Retire it now"}
            </Btn>
          </div>
        </div>
      }
    >
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        <Para>
          {ca.algorithm} · <Mono>{ca.fingerprint}</Mono>. Its key is wiped now
          {ca.issuer === "hashicorp" ? " (Cronomicon stops signing with this Vault / OpenBao CA now)" : ""}, every unexpired certificate it
          signed is revoked. This cannot be undone. <strong>Its line stays on the hosts until you remove it</strong>, a separate
          step: on Scopes, run <strong>Remove retired CAs from the hosts</strong> on each scope whose hosts trust it (Retire does
          not remove it).
        </Para>
        {leavesNoIssuer && (
          <div role="note" style={{ display: "flex", flexDirection: "column", gap: 6 }}>
            <Para tone="warning">
              {agencyName} is left with no issuer: nothing is signed until it makes one, and a new CA cannot be put on the hosts
              by a setup run, which itself logs in with a certificate.
            </Para>
            {scopes.loading ? (
              <InlineLoading what="the certificate scopes" />
            ) : certScopes.length > 0 ? (
              <Para tone="warning">
                These scopes log in with certificates and lose their way to their hosts: {certScopes.join(", ")}. The ways back:
                switch a scope back to keys while its static key is still on its hosts, or run the published playbook by hand
                with the break-glass key.
              </Para>
            ) : (
              <Para>No scope of {agencyName} logs in with certificates now.</Para>
            )}
          </div>
        )}
        <Para>
          {ca.issuer === "hashicorp"
            ? "If the leak was through Cronomicon (its database), the CA's key never left the store: rotating the agency's store credential ends what the leak gave, and this CA need not be retired."
            : otherBuiltin
              ? `Every CA Cronomicon keeps for ${agencyName} is in the same database under the same key: if this one leaked through Cronomicon (its database with its key, a stolen backup with the key file), the others did too, and should be retired as well.`
              : "If the leak was through Cronomicon (its database with its key, a stolen backup with the key file), find and close that first."}
        </Para>
        <label style={{ display: "flex", gap: 8, alignItems: "flex-start", fontSize: c.fontSm, color: c.textSec }}>
          <input type="checkbox" checked={understood} onChange={(e) => setUnderstood(e.target.checked)} style={{ marginTop: 3 }} />
          <span>I understand this CA is wiped now and cannot come back.</span>
        </label>
      </div>
    </Modal>
  );
}

function PublishedFilesCard({ agency }: { agency: string }) {
  // 2.7.0: folded by default and remembered. It loads nothing until a button
  // is pressed, so a folded one hides no warning.
  const [open, setOpen] = useSectionOpen("settings.sshCertFiles", false);
  const [shown, setShown] = useState<"trusted" | "revoked" | null>(null);
  const [text, setText] = useState<string>("");
  const [err, setErr] = useState<string | null>(null);

  async function show(which: "trusted" | "revoked") {
    setErr(null);
    const res =
      which === "trusted"
        ? await api.GET("/agencies/{agencyId}/ssh-ca/trusted-user-ca-keys", { params: { path: { agencyId: agency } }, parseAs: "text" })
        : await api.GET("/agencies/{agencyId}/ssh-ca/revoked-keys", { params: { path: { agencyId: agency } }, parseAs: "text" });
    if (res.error) {
      setErr(errMsg(res.error));
      return;
    }
    setText(String(res.data ?? ""));
    setShown(which);
  }

  return (
    <Disclosure title="Files for the hosts" summary="The trusted CA file and the revoked keys file" open={open} onToggle={() => setOpen(!open)}>
      <div style={{ display: "flex", flexDirection: "column", gap: 10, padding: "8px 4px 4px" }}>
        <Para>
          The setup playbook writes both files for the scopes it prepares. For hosts set up by your own configuration management,
          or by hand, use them as they are.
        </Para>
        <Para tone="muted">The trusted CA file (sshd's TrustedUserCAKeys). {ORDER_WORDS}</Para>
        <Para tone="muted">
          The revoked keys file (sshd's RevokedKeys): the keys of revoked certificates that have not expired. A revoke takes
          effect on a host only once this file reaches it.
        </Para>
        <div style={{ display: "flex", gap: 8 }}>
          <Btn small onClick={() => show("trusted")}>
            Show the trusted CA file
          </Btn>
          <Btn small onClick={() => show("revoked")}>
            Show the revoked keys file
          </Btn>
        </div>
        {err && <Para tone="danger">{err}</Para>}
      </div>
      {shown && (
        <Modal title={shown === "trusted" ? "The trusted CA file" : "The revoked keys file"} onClose={() => setShown(null)} wide>
          <div style={{ display: "flex", flexDirection: "column", gap: 8 }}>
            {shown === "trusted" && <Para tone="muted">{ORDER_WORDS}</Para>}
            <div>
              <CopyButton text={text} label="Copy" />
            </div>
            <pre
              style={{
                margin: 0,
                padding: 10,
                background: c.panelInput,
                borderRadius: c.radiusChip,
                fontFamily: c.mono,
                fontSize: c.fontXs,
                whiteSpace: "pre-wrap",
                wordBreak: "break-all",
              }}
            >
              {text || "(empty)"}
            </pre>
          </div>
        </Modal>
      )}
    </Disclosure>
  );
}
