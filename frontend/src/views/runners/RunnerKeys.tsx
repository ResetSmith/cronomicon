import type React from "react";
import { api } from "../../api/client";
import type { components } from "../../api/schema";
import { useGet, rows } from "../../hooks";
import { c } from "../../theme";
import { Btn, Section } from "../../components/ui";
import { fmtStampFull } from "../../utils/datetime";

// A runner's SSH keys (2.5.7 RK6, the Runners view's half; RK-19's runner
// page): where it writes delivered keys and secret files, the keys assigned to
// it, the unrestricted keys of its agency it could be handed, the keys it keeps
// on its own host (with the stored key each matches), whether those may be
// used, and the connection test. What it shows is the runner's report and the
// server's assignments; it decides nothing.

type Credential = components["schemas"]["SshCredential"];

/** What the section reads of a runner: the Runners view's own row type and the
 * API's both fit it. */
export interface KeysRunner {
  id?: string;
  name?: string;
  kind?: string;
  secretStorage?: string | null;
  registeredAt?: string;
  features?: string[];
  toolchains?: unknown;
  managedSettings?: unknown;
  ownerAgency?: { id?: string; name?: string };
}
type Runner = KeysRunner;

interface LocalKey {
  name: string;
  source: string;
  fingerprint: string;
}

/** The line the local-keys switch carries wherever it is shown (RK-18 as
 * amended 2026-12-02): the switch's one limit, said beside it. */
export const LOCAL_KEYS_LIMIT =
  "It cannot stop an Ansible or Terraform run's ssh from offering the agent account's own default keys in ~/.ssh " +
  "(for an installed agent, its state directory, e.g. /var/lib/cronomicon-runner/.ssh): check that directory holds no private key.";

/** The label of one row of the section's list: the detail panels' field-label type. */
const rowLabel = (): React.CSSProperties => ({
  fontSize: c.fontXs,
  fontFamily: c.sansCond,
  fontWeight: 600,
  color: c.textMuted,
  textTransform: "uppercase",
  letterSpacing: 0.7,
  paddingTop: 2,
});

/** Words for the runner's reported storage. */
export function storageWords(runner: Runner): { text: string; warn: boolean } {
  switch (runner.secretStorage) {
    case "memory":
      return { text: "Memory-backed (a tmpfs): delivered keys and secret files are written to memory and removed when each run ends.", warn: false };
    case "disk":
      return { text: "Disk: delivered keys and secret files are written to disk for the length of each run.", warn: true };
    default:
      return { text: "Not reported, so counted as disk.", warn: true };
  }
}

export function RunnerKeysSection({
  runner,
  canConfig,
  onTestConnection,
}: {
  runner: Runner;
  /** configureApp on the runner's owner: the assigned keys are read, and a test asked for, by its managers. */
  canConfig: boolean;
  onTestConnection: (runner: { id: string; name: string }, keys: { id: string; label: string }[]) => void;
}) {
  const local = runner.kind === "server";
  const assignedQ = useGet<unknown>(
    () => (canConfig && runner.id ? api.GET("/runners/{id}/keys", { params: { path: { id: runner.id } } }) : Promise.resolve({ data: undefined })),
    [runner.id, canConfig],
  );
  const assigned = ((assignedQ.data as { keys?: { credentialId: string; label: string }[] } | undefined)?.keys ?? []).map((k) => ({
    id: k.credentialId,
    label: k.label,
  }));
  const keysQ = useGet<unknown>(() => api.GET("/ssh/credentials"), [runner.id]);
  const agencyKeys = rows<Credential>(keysQ.data).filter((k) => k.ownerAgency === runner.ownerAgency?.name);
  const unrestricted = agencyKeys.filter((k) => !k.runnerRestricted);
  const byFingerprint = new Map<string, string[]>();
  for (const k of agencyKeys) {
    if (!k.fingerprint) continue;
    byFingerprint.set(k.fingerprint, [...(byFingerprint.get(k.fingerprint) ?? []), k.label]);
  }
  const localKeys = ((runner.toolchains as { localKeys?: LocalKey[] } | null | undefined)?.localKeys ?? []) as LocalKey[];
  const switchOff = (runner.managedSettings as { localKeys?: boolean } | undefined)?.localKeys === false;
  const storage = storageWords(runner);
  const canTest = canConfig && !local && (runner.features ?? []).includes("test-connection") && !!runner.id;
  const testable = [...assigned, ...unrestricted.filter((u) => !assigned.some((a) => a.id === u.id)).map((u) => ({ id: u.id, label: u.label }))];
  const runnerName = runner.name ?? runner.id ?? "";
  // 2.7.0: what a folded section still says, from the warnings drawn below.
  const marks = [
    !local && storage.warn ? "written to disk" : "",
    unrestricted.length > 0 ? `${unrestricted.length} unrestricted` : "",
    !local && localKeys.length > 0 && !switchOff ? "keeps keys of its own" : "",
  ].filter(Boolean);

  return (
    <Section
      collapseId="runners.sshKeys"
      mark={marks.length ? `⚠ ${marks.join(" · ")}` : undefined}
      title="SSH keys"
      info={
        <>
          Which keys this runner may be handed, and the keys it keeps on its own host. A restricted key reaches only the runners it is
          assigned to (Env Vars → SSH Keys); an unrestricted one, any runner of its agency.
        </>
      }
      actions={
        canTest ? (
          <Btn small onClick={() => onTestConnection({ id: runner.id!, name: runnerName }, testable)} disabled={testable.length === 0} title={testable.length === 0 ? "No key of this runner's agency reaches it" : undefined}>
            Test a connection…
          </Btn>
        ) : undefined
      }
    >
      {/* 2.7.0 — a labelled list, one fact a row, where five run-in
          paragraphs each began with a bold word. Every sentence is kept. */}
      <dl aria-label="This runner's SSH keys" style={{ display: "grid", gridTemplateColumns: "minmax(96px, max-content) minmax(0, 1fr)", gap: "10px 16px", margin: 0, fontSize: c.fontSm }}>
        {!local && (
          <>
            <dt style={rowLabel()}>Storage</dt>
            <dd style={{ margin: 0 }}>
              <span style={{ color: storage.warn ? c.warning : c.textSec }}>{storage.text}</span>
              {runner.registeredAt && <div style={{ color: c.textMuted, fontSize: c.fontXs, marginTop: 2 }}>Last reported {fmtStampFull(runner.registeredAt)}.</div>}
            </dd>
          </>
        )}
        {canConfig && (
          <>
            <dt style={rowLabel()}>Assigned</dt>
            <dd style={{ margin: 0 }}>
              {assigned.length > 0 ? assigned.map((k) => k.label).join(", ") : <span style={{ color: c.textMuted }}>none</span>}
            </dd>
          </>
        )}
        {unrestricted.length > 0 && (
          <>
            <dt style={rowLabel()}>Unrestricted</dt>
            <dd style={{ margin: 0, color: c.warning }}>
              {unrestricted.length === 1 ? "One key" : `${unrestricted.length} keys`} of {runner.ownerAgency?.name ?? "its agency"} can also be handed to it, as to any of
              its runners ({unrestricted.map((k) => k.label).join(", ")}): assign them to restrict them.
            </dd>
          </>
        )}
        {!local && (
          <>
            <dt style={rowLabel()}>Kept on this runner</dt>
            <dd style={{ margin: 0 }}>
            {localKeys.length === 0 ? (
              <span style={{ color: c.textMuted }}>none reported</span>
            ) : (
              <ul style={{ margin: 0, paddingLeft: 18 }}>
                {localKeys.map((k) => {
                  const match = byFingerprint.get(k.fingerprint);
                  return (
                    <li key={`${k.source}:${k.name}`}>
                      <code style={{ fontFamily: c.mono }}>{k.name}</code> <span style={{ color: c.textSec }}>({k.source})</span>
                      {match ? <span> — the stored key {match.join(", ")}</span> : k.fingerprint === "unreadable" ? <span style={{ color: c.textMuted }}> — fingerprint unreadable</span> : null}
                    </li>
                  );
                })}
              </ul>
            )}
            <div style={{ color: switchOff ? c.textSec : c.warning, marginTop: 4 }}>
              {switchOff
                ? "Allow keys kept on this runner: off. Runs use only the keys Cronomicon delivers."
                : "Allow keys kept on this runner: on. Cronomicon does not seal, record or revoke these keys; switch them off in the managed settings."}
            </div>
            <div style={{ color: c.textMuted, fontSize: c.fontXs, marginTop: 2 }}>{LOCAL_KEYS_LIMIT}</div>
            </dd>
          </>
        )}
      </dl>
    </Section>
  );
}
