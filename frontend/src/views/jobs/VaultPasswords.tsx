import { useState } from "react";
import { c } from "../../theme";
import { Btn, Input, Select, inputStyle } from "../../components/ui";
import type { components } from "../../api/schema";

// 2.5.6 VP-1, VP-2 — the Ansible Vault password(s) a job names: the secret that
// holds each one and, when there are several, the vault id each is for. Names
// only, as the become password is. From 2.5.7 (RK-20, RK-21) they are what
// decrypts: delivered to the runner for the one run, and the runner's own
// password file is ignored. Every place the field is shown says so.

export type VaultPassword = components["schemas"]["JobVaultPassword"];

/** RK-20's sentence, stated once so the composer, the job's panel and the Run
 * dialog agree. */
export const VAULT_PASSWORD_DELIVERED =
  "Given to the run for that run only; a run whose password cannot be read does not start. The runner's own password file is not used.";

/**
 * The list the composer sends: trimmed, blank rows dropped. Always a list, so
 * the full-replace PUT clears a removed password rather than keeping it; the
 * server's rules (an id on each of several, ids unique, a plain label) are left
 * to the server, which names the row it refuses.
 */
export function vaultPasswordsToWire(rows: VaultPassword[]): VaultPassword[] {
  return rows
    .map((r) => ({ id: (r.id ?? "").trim(), secret: r.secret.trim() }))
    .filter((r) => r.id !== "" || r.secret !== "");
}

/** One password with no vault id: Ansible's default id, the one-entry form. */
function isSingle(rows: VaultPassword[]): boolean {
  return rows.length === 0 || (rows.length === 1 && !(rows[0].id ?? "").trim());
}

const control = (enabled: boolean): React.CSSProperties => ({
  ...inputStyle(),
  fontFamily: c.sans,
  cursor: enabled ? "pointer" : "not-allowed",
  opacity: enabled ? 1 : 0.6,
});

function SecretOptions({ secretKeys, current }: { secretKeys: string[]; current: string }) {
  return (
    <>
      {secretKeys.map((k) => (
        <option key={k} value={k}>
          {k}
        </option>
      ))}
      {current && !secretKeys.includes(current) && <option value={current}>{current} (missing)</option>}
    </>
  );
}

/**
 * The composer's control. One select while the job names one password with no
 * vault id (most jobs); "Several vault ids…" turns it into rows of id and
 * secret, as `vault_passwords:` in Git. Disabled without Manage variables & secrets, the
 * rule binding a become password carries.
 */
export function VaultPasswordsField({
  value,
  onChange,
  secretKeys,
  enabled,
  disabledReason,
}: {
  value: VaultPassword[];
  onChange: (next: VaultPassword[]) => void;
  secretKeys: string[];
  enabled: boolean;
  disabledReason: string;
}) {
  // Rows once asked for; a loaded job with ids opens in rows on its own.
  const [asked, setAsked] = useState(false);
  const rowsMode = asked || !isSingle(value);
  const title = enabled ? undefined : disabledReason;

  if (!rowsMode) {
    const current = value[0]?.secret ?? "";
    return (
      <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
        <Select
          aria-label="Ansible Vault password"
          style={control(enabled)}
          value={current}
          disabled={!enabled}
          title={title}
          onChange={(e) => onChange(e.target.value ? [{ id: "", secret: e.target.value }] : [])}
        >
          <option value="">&mdash; none &mdash;</option>
          <SecretOptions secretKeys={secretKeys} current={current} />
        </Select>
        <div>
          <Btn small disabled={!enabled} title={title} onClick={() => setAsked(true)}>
            Several vault ids…
          </Btn>
        </div>
      </div>
    );
  }

  const rows = value.length > 0 ? value : [{ id: "", secret: "" }];
  const set = (i: number, patch: Partial<VaultPassword>) =>
    onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
      {rows.map((r, i) => (
        <div key={i} style={{ display: "flex", gap: 8, alignItems: "center" }}>
          <Input
            aria-label={`Vault id ${i + 1}`}
            placeholder="vault id, e.g. prod"
            style={{ ...control(enabled), cursor: enabled ? "text" : "not-allowed", flex: "0 1 180px", fontFamily: c.mono }}
            value={r.id ?? ""}
            disabled={!enabled}
            title={title}
            onChange={(e) => set(i, { id: e.target.value })}
          />
          <Select
            aria-label={`Vault password secret ${i + 1}`}
            style={{ ...control(enabled), flex: "1 1 200px" }}
            value={r.secret}
            disabled={!enabled}
            title={title}
            onChange={(e) => set(i, { secret: e.target.value })}
          >
            <option value="">&mdash; pick a secret &mdash;</option>
            <SecretOptions secretKeys={secretKeys} current={r.secret} />
          </Select>
          <Btn small disabled={!enabled} title={title} ariaLabel={`Remove vault id ${i + 1}`} onClick={() => onChange(rows.filter((_, j) => j !== i))}>
            Remove
          </Btn>
        </div>
      ))}
      <div>
        <Btn small disabled={!enabled} title={title} onClick={() => onChange([...rows, { id: "", secret: "" }])}>
          Add a vault id
        </Btn>
      </div>
    </div>
  );
}

/**
 * The job panel's value: each password's secret, with its vault id when it
 * has one. Read-only; the composer authors it, Git for a Git job.
 */
export function VaultPasswordsValue({ passwords }: { passwords: VaultPassword[] }) {
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 2 }}>
      {passwords.map((p, i) => (
        <span key={i} style={{ fontFamily: c.mono }}>
          {p.id ? `${p.id}: ` : ""}
          {p.secret}
        </span>
      ))}
      <span style={{ fontSize: c.fontXs, color: c.textMuted }}>{VAULT_PASSWORD_DELIVERED}</span>
    </div>
  );
}
