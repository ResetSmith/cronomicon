import { Fragment, useState } from "react";
import { api, csrfHeader, errMsg } from "../../api/client";
import { GLOBAL_AGENCY, type AgencyRef } from "../../api/access";
import { REPAIR_HINT, RepairDialog, useRepairAllowed, vaultChangesOf, type RepairBody, type VaultChange } from "../../components/RepairDialog";
import { useGet, rows } from "../../hooks";
import { Btn } from "../../components/ui";
import { c } from "../../theme";
import { inputStyle } from "./ui";
import { globalAgencyName } from "../../globalName";

type Kind = "secret" | "env-var" | "ssh-credential" | "host";

const NOUN: Record<Kind, string> = { secret: "secret", "env-var": "variable", "ssh-credential": "SSH key", host: "host record" };
const ROUTE = {
  secret: "/secret-agencies",
  "env-var": "/env-var-agencies",
  "ssh-credential": "/ssh-credential-agencies",
} as const;

/**
 * MoveAgency — repair the agency of a secret, variable or SSH key (v2.3.0;
 * a repair since 2.4.0 I4, IN-7; the owner's answer to question 48).
 *
 * Each belongs to exactly one agency, which owns it: its administrators change
 * it and only its runs may use it (Global's too, since 2.4.0, §0a). The
 * owner is chosen at creation. Since 2.4.0 it does not change by an agency
 * administrator's move: another agency gets one by making it again. What is
 * left is a global administrator's repair of a placement that was a mistake,
 * with a reason written to the audit log (`PUT /{kind}-agencies` with
 * `{repair, reason, assignments}`).
 *
 * A global administrator gets the control, offering every agency but the one
 * it is in, and never Central, which owns none since 2.5.3 (CA-1): the way out
 * of what it held before (CA-17). Anyone else reads that the agency does not
 * change (REPAIR_HINT).
 *
 * A host record (2.5.3 CA-17) is moved by their own full update
 * with the new owner and the repair: the caller gives it as `send`.
 */
export function MoveAgency({
  kind,
  id,
  name,
  ownerName,
  canRepair,
  send,
  onMoved,
  onError,
  inline,
}: {
  kind: Kind;
  id: string;
  /** The row's own name (a key, a label), for the confirmation. */
  name: string;
  /** The owning agency's NAME, as the row reports it; "Global" for Global's. */
  ownerName?: string | null;
  /** The row's own canRepair (R8); without it, whether the caller is a global administrator. */
  canRepair?: boolean;
  /** Sends the move to `targetId` (a host record); the assignments route otherwise. */
  send?: (targetId: string, repair: RepairBody) => Promise<{ error?: unknown }>;
  onMoved: (message: string) => void;
  onError: (message: string) => void;
  /** 2.6.2 — the button alone, for a panel's action strip; the sentence beside it becomes its tooltip. */
  inline?: boolean;
}) {
  const globalAdmin = useRepairAllowed();
  const allowed = canRepair ?? globalAdmin;
  const catalogQ = useGet<unknown>(() => api.GET("/agencies"), []);
  const catalog = rows<{ id: string; name: string }>(catalogQ.data);
  // The dialog is open from the button until a move or a cancel; the agency
  // is picked inside it.
  const [open, setOpen] = useState(false);
  const [target, setTarget] = useState<AgencyRef | null>(null);
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState("");
  // A move of a Vault-backed row to another Vault waits for "Move anyway"
  // (2.5.1 SG6.2).
  const [vaultChanges, setVaultChanges] = useState<VaultChange[] | null>(null);

  const owner = ownerName || globalAgencyName();
  const ownerId = owner === globalAgencyName() ? GLOBAL_AGENCY : catalog.find((a) => a.name === owner)?.id;
  const candidates: AgencyRef[] = catalog.filter((a) => a.id !== GLOBAL_AGENCY && a.id !== ownerId);

  if (!allowed) {
    return <div style={{ marginTop: 10, paddingTop: 10, borderTop: `1px solid ${c.borderLight}`, fontSize: c.fontXs, color: c.textMuted }}>Owned by {owner}. {REPAIR_HINT}</div>;
  }
  if (catalog.length === 0 || candidates.length === 0) return null;

  const move = async (rep: RepairBody) => {
    if (!target) return;
    setBusy(true);
    setRefusal("");
    const { error } = send
      ? await send(target.id, rep)
      : await api.PUT(ROUTE[kind as keyof typeof ROUTE], {
          params: { header: csrfHeader },
          body: { ...rep, assignments: [{ id, agencyIds: [target.id] }] } as never,
        });
    setBusy(false);
    const changes = vaultChangesOf(error);
    if (changes) {
      setVaultChanges(changes);
      return;
    }
    if (error) {
      setRefusal(errMsg(error));
      onError(`Repair failed: ${errMsg(error)}`);
      return;
    }
    const to = target.name;
    setOpen(false);
    setTarget(null);
    setVaultChanges(null);
    onMoved(`${name} now belongs to ${to}`);
  };

  const close = () => {
    setOpen(false);
    setTarget(null);
    setRefusal("");
    setVaultChanges(null);
  };

  const why = `Owned by ${owner}. Moving it is a repair of a placement that was a mistake.`;
  const Wrap = inline ? Fragment : "div";
  const wrapProps = inline
    ? {}
    : { style: { marginTop: 10, paddingTop: 10, borderTop: `1px solid ${c.borderLight}`, display: "flex", alignItems: "center", gap: 10, flexWrap: "wrap" } as const };
  return (
    <Wrap {...wrapProps}>
      <Btn small onClick={() => setOpen(true)} disabled={busy} ariaLabel={`Move ${name} to another agency`} title={inline ? why : undefined}>
        Move to another agency…
      </Btn>
      {!inline && <span style={{ fontSize: c.fontXs, color: c.textMuted }}>{why}</span>}
      {open && (
        <RepairDialog
          title={`Move ${name} to another agency`}
          message={
            <>
              <p style={{ margin: "0 0 10px" }}>
                This moves the {NOUN[kind]}: it is not copied. It leaves {owner} and belongs to the agency you pick. To give another agency its own
                copy, that agency adds its own {NOUN[kind]}.
              </p>
              <label style={{ display: "block", fontSize: c.fontXs, color: c.textSec, marginBottom: 10 }}>
                Move to
                <select
                  aria-label="Move to"
                  value={target?.id ?? ""}
                  disabled={busy}
                  onChange={(e) => {
                    setRefusal("");
                    setVaultChanges(null);
                    setTarget(candidates.find((x) => x.id === e.target.value) ?? null);
                  }}
                  style={{ ...inputStyle(), display: "block", marginTop: 4, fontSize: c.fontSm, cursor: "pointer" }}
                >
                  <option value="">Pick an agency…</option>
                  {candidates.map((a) => (
                    <option key={a.id} value={a.id}>
                      {a.name}
                    </option>
                  ))}
                </select>
              </label>
              {target && (
                <>
                  {target.name}'s administrators will manage it, and only {target.name}'s runs will use it.{" "}
                  {ownerId === GLOBAL_AGENCY
                    ? `No run uses it while ${owner} holds it.`
                    : `${owner}'s runs that use this ${NOUN[kind]} will stop finding it the next time they start. Check where it is used before moving it.`}
                </>
              )}
            </>
          }
          confirmLabel={target ? `Move to ${target.name}` : "Move"}
          confirmDisabled={!target}
          busy={busy}
          error={refusal}
          vaultChanges={vaultChanges}
          onCancel={close}
          onConfirm={move}
        />
      )}
    </Wrap>
  );
}
