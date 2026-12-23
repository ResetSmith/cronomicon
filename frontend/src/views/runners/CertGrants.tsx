import { useEffect, useState, type ReactNode } from "react";
import { api, csrfHeader, errMsg } from "../../api/client";
import type { components } from "../../api/schema";
import { useGet } from "../../hooks";
import { c } from "../../theme";
import { Btn, InfoBody, InfoToggle, InlineLoading, Section, fieldLabelStyle, inputStyle, smallControl, Para } from "../../components/ui";
import { GLOBAL_AGENCY } from "../../api/access";
import { byCount, count } from "../../utils/words";

// A runner's SSH certificate grants and source addresses (2.5.8 SC6c; SC-9,
// SC-15, SC-25): which logins it may be certified for on which scopes of its
// agency, and the addresses every certificate it is issued is held to.
// Removing a grant is the revoke. configureApp on the runner's owner.

type Grants = components["schemas"]["RunnerCertGrants"];
type GrantIn = components["schemas"]["CertGrantInput"];
type Scope = { id?: string; scope?: string; name?: string | null; agencies?: { id: string; name: string }[] };


// A sub-heading and, behind its ⓘ, what the thing is (2.7.0). The two
// explanations were paragraphs above each control, on every expansion of
// every runner; what a SAVE will do stays inline, where it is conditional.
function Label({ children, info }: { children: ReactNode; info?: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <div style={{ display: "flex", alignItems: "center", gap: 8, marginBottom: 6 }}>
        <span style={fieldLabelStyle("0")}>{children}</span>
        {info != null && <InfoToggle open={open} onToggle={() => setOpen((v) => !v)} />}
      </div>
      {info != null && open && <InfoBody margin="0 0 8px">{info}</InfoBody>}
    </>
  );
}

const key = (g: GrantIn) => `${g.scopeId}\u0000${g.principal}`;

/** Whether a runner has the section at all: the caller lays the panel out around it. */
export function runnerShowsCertGrants({ kind, ownerAgencyId, canConfig }: { kind?: string; ownerAgencyId?: string; canConfig: boolean }): boolean {
  return canConfig && kind !== "server" && !!ownerAgencyId && ownerAgencyId !== GLOBAL_AGENCY;
}

/** The grants and source addresses of one agent. Nothing for the local runner or a runner of the built-in agency. */
export function RunnerCertGrantsSection({
  runnerId,
  kind,
  ownerAgencyId,
  canConfig,
}: {
  runnerId: string;
  kind?: string;
  ownerAgencyId?: string;
  canConfig: boolean;
}) {
  const [gone, setGone] = useState(0);
  const [holds, setHolds] = useState<boolean | null>(null);
  if (!ownerAgencyId || !runnerShowsCertGrants({ kind, ownerAgencyId, canConfig })) return null;
  return (
    // Kept mounted while folded: the grants and addresses are a draft until
    // saved, and a grant whose scope is gone is the folded section's mark.
    <Section
      title="SSH certificates"
      collapseId="runners.certificates"
      keepMounted
      mark={gone > 0 ? `⚠ ${gone} grant${byCount(gone, "", "s")} for a scope that is gone` : undefined}
      unset={holds == null ? undefined : !holds && "No grants"}
    >
      <Body runnerId={runnerId} ownerAgencyId={ownerAgencyId} onGone={setGone} onHolds={setHolds} />
    </Section>
  );
}

function Body({
  runnerId,
  ownerAgencyId,
  onGone,
  onHolds,
}: {
  runnerId: string;
  ownerAgencyId: string;
  onGone?: (n: number) => void;
  /** Whether anything is stored for it (a grant, an address, or a list that cannot be read); null while unread. */
  onHolds?: (holds: boolean | null) => void;
}) {
  const [bump, setBump] = useState(0);
  const q = useGet<Grants>(() => api.GET("/runners/{id}/cert-grants", { params: { path: { id: runnerId } } }), [runnerId, bump]);
  const scopes = useGet<Scope[]>(() => api.GET("/scopes"), []);
  const ownScopes = (Array.isArray(scopes.data) ? scopes.data : []).filter((s) => s.agencies?.[0]?.id === ownerAgencyId && s.id);

  const [list, setList] = useState<(GrantIn & { scopeName?: string; scopeGone?: boolean })[]>([]);
  const [addScope, setAddScope] = useState("");
  const [addLogin, setAddLogin] = useState("");
  const [addresses, setAddresses] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [note, setNote] = useState<string | null>(null);

  const stored = q.data;
  // Each half is reset only when ITS stored value changes, so saving one (or a
  // Refresh) keeps the other's unsaved edits (the review of SC6, finding 7).
  const storedGrantsKey = JSON.stringify(stored?.grants ?? null);
  const storedAddrKey = JSON.stringify(stored?.certSourceAddresses ?? null);
  useEffect(() => {
    if (!stored) return;
    setList((stored.grants ?? []).map((g) => ({ scopeId: g.scopeId ?? "", principal: g.principal ?? "", scopeName: g.scopeName, scopeGone: g.scopeGone })));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [storedGrantsKey]);
  useEffect(() => {
    if (!stored) return;
    setAddresses((stored.certSourceAddresses ?? []).join("\n"));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [storedAddrKey]);

  const goneCount = list.filter((g) => g.scopeGone).length;
  useEffect(() => {
    onGone?.(goneCount);
  }, [goneCount, onGone]);
  const holds = stored
    ? (stored.grants ?? []).length > 0 || (stored.certSourceAddresses ?? []).length > 0 || !!stored.certSourceAddressesUnreadable
    : null;
  useEffect(() => {
    onHolds?.(holds);
  }, [holds, onHolds]);

  if (q.loading && !stored) return <InlineLoading what="the runner's certificate grants" />;
  if (q.error || !stored) return <Para tone="danger">{q.error ?? "Not available."}</Para>;

  const scopeLabel = (g: { scopeId: string; scopeName?: string }) =>
    g.scopeId === "" ? "every scope of the agency" : g.scopeName || ownScopes.find((s) => s.id === g.scopeId)?.name || g.scopeId;
  const storedKeys = new Set((stored.grants ?? []).map((g) => key({ scopeId: g.scopeId ?? "", principal: g.principal ?? "" })));
  const listKeys = new Set(list.map(key));
  const changed = storedKeys.size !== listKeys.size || [...storedKeys].some((k) => !listKeys.has(k));
  const removing = [...storedKeys].filter((k) => !listKeys.has(k)).length;
  const storedAddresses = (stored.certSourceAddresses ?? []).join("\n");
  const unreadable = !!stored.certSourceAddressesUnreadable;
  const addrList = addresses
    .split(/[\s,]+/)
    .map((a) => a.trim())
    .filter(Boolean);

  async function saveGrants() {
    setBusy(true);
    setErr(null);
    setNote(null);
    const { data, error } = await api.PUT("/runners/{id}/cert-grants", {
      params: { path: { id: runnerId }, header: csrfHeader },
      body: { grants: list.map(({ scopeId, principal }) => ({ scopeId, principal })) },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    if ((data?.revoked ?? 0) > 0) setNote(`Saved. ${count(data?.revoked ?? 0, "unexpired certificate")} the removed grants covered ${byCount(data?.revoked ?? 0, "was", "were")} revoked.`);
    else setNote("Saved.");
    setBump((b) => b + 1);
  }

  async function saveAddresses() {
    setBusy(true);
    setErr(null);
    setNote(null);
    const { error } = await api.PUT("/runners/{id}/cert-source-addresses", {
      params: { path: { id: runnerId }, header: csrfHeader },
      body: { addresses: addrList },
    });
    setBusy(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setNote("Saved.");
    setBump((b) => b + 1);
  }

  const add = () => {
    const g = { scopeId: addScope, principal: addLogin.trim() };
    if (!g.principal || listKeys.has(key(g))) return;
    setList((l) => [...l, g]);
    setAddLogin("");
  };

  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
      <div>
        <Label
          info={
            <>
              A grant lets this runner be certified for a login on a scope of its agency, or on every scope of it. A scope that logs
              in with certificates runs only on a runner holding a grant for it. Removing a grant is the revoke: the runner's
              unexpired certificates it covered are revoked, and stop working on a host once the agency's revoked-keys file reaches
              it (a setup run writes it); until then they work until they expire.
            </>
          }
        >
          SSH certificate grants
        </Label>
        <div style={{ display: "flex", flexDirection: "column", gap: 4 }}>
          {list.length === 0 && <Para tone="muted">No grants.</Para>}
          {list.map((g) => (
            <div key={key(g)} style={{ display: "flex", gap: 8, alignItems: "center", fontSize: c.fontSm }}>
              <span>
                <strong>{g.principal}</strong> on {scopeLabel(g)}
              </span>
              {g.scopeGone && <span style={{ color: c.warning }}>— the scope is gone: this grants nothing</span>}
              <Btn small dangerQuiet onClick={() => setList((l) => l.filter((x) => key(x) !== key(g)))} ariaLabel={`Remove ${g.principal} on ${scopeLabel(g)}`}>
                Remove
              </Btn>
            </div>
          ))}
        </div>
        <div style={{ display: "flex", gap: 8, alignItems: "flex-end", flexWrap: "wrap", marginTop: 8 }}>
          <label style={{ fontSize: c.fontSm, display: "flex", flexDirection: "column", gap: 4 }}>
            Scope
            <select aria-label="Grant on scope" value={addScope} onChange={(e) => setAddScope(e.target.value)} style={{ ...smallControl(), width: 220 }}>
              <option value="">Every scope of the agency</option>
              {ownScopes.map((s) => (
                <option key={s.id} value={s.id}>
                  {s.scope}
                </option>
              ))}
            </select>
          </label>
          <label style={{ fontSize: c.fontSm, display: "flex", flexDirection: "column", gap: 4 }}>
            Login
            <input aria-label="Grant for login" value={addLogin} onChange={(e) => setAddLogin(e.target.value)} placeholder="deploy" style={{ ...smallControl(), width: 140 }} />
          </label>
          <Btn small onClick={add} disabled={!addLogin.trim()}>
            Add
          </Btn>
          <Btn small primary onClick={saveGrants} disabled={busy || !changed}>
            {busy ? "Saving…" : "Save grants"}
          </Btn>
        </div>
        {removing > 0 && <Para tone="warning">Saving removes {count(removing, "grant")}, and revokes the unexpired certificates they covered.</Para>}
      </div>

      <div>
        <Label
          info={
            <>
              The addresses and CIDR blocks this runner reaches its hosts from, as the hosts see them (through any NAT): every
              certificate issued to it is good only from them. Empty, a certificate is good from any address. No host names.
            </>
          }
        >
          Certificate source addresses
        </Label>
        {unreadable ? (
          // 2.5.9 FOa: the stored list does not parse (a hand edit). Signing
          // is refused until it is replaced; an empty list here is not "none".
          <Para tone="danger">
            The stored source addresses cannot be read, so no certificate is signed for this runner until they are replaced. Enter
            the addresses below and save them.
          </Para>
        ) : (
          (stored.grants ?? []).length > 0 &&
          (stored.certSourceAddresses ?? []).length === 0 && (
            <Para tone="warning">This runner holds grants and has no source addresses, so its certificates are good from anywhere.</Para>
          )
        )}
        <textarea
          aria-label="Certificate source addresses"
          value={addresses}
          onChange={(e) => setAddresses(e.target.value)}
          rows={2}
          placeholder="203.0.113.7 or 10.20.0.0/16, one per line"
          style={{ ...inputStyle(), fontFamily: c.mono, fontSize: c.fontXs, marginTop: 6 }}
        />
        <Para tone="muted">Addresses and CIDR blocks as the hosts see them, one per line. No host names.</Para>
        <div style={{ marginTop: 6 }}>
          <Btn
            small
            primary
            onClick={saveAddresses}
            // Unreadable: saving nothing would sign from any address, so the
            // repair names at least one (an untouched Save is never it).
            disabled={busy || (unreadable ? addrList.length === 0 : addrList.join("\n") === storedAddresses)}
          >
            Save addresses
          </Btn>
        </div>
      </div>
      {err && <Para tone="danger">{err}</Para>}
      {note && (
        <div role="status">
          <Para tone="success">{note}</Para>
        </div>
      )}
    </div>
  );
}
