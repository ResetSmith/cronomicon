import { useEffect, useState } from "react";
import { api } from "../../api/client";
import type { components } from "../../api/schema";
import { c } from "../../theme";
import { GLOBAL_ADMIN_VIEW_ONLY, globalOnly } from "../../api/globalAdmin";
import { Btn, Card, ReadOnlyFields, SaveBtn, SettingRow, Status, Toggle, csrfHeader, errMsg, fmtDateTime, inputStyle, useSettingForm } from "./ui";
import { AlertBanner, Rule } from "../../components/ui";
import { fmtInAppZone } from "../../utils/datetime";

type VaultConfig = components["schemas"]["VaultConfig"];
type LogStorageConfig = components["schemas"]["LogStorageConfig"];
type ObservabilityConfig = components["schemas"]["ObservabilityConfig"];

const wide = (): React.CSSProperties => ({ ...inputStyle(), width: 280 });

// G-1 (A-19) — Vault's status arrives as a wire enum (ok | degraded |
// unconfigured) and was rendered raw, so a settings page read `unconfigured` in
// an app that shows an operator no other wire value anywhere. These are the
// words for it. Not statusLabel's business: this is a connection state, not a
// run result, and folding an unrelated vocabulary into that function is how the
// two would start drifting into each other.
const VAULT_STATUS: Record<string, string> = {
  ok: "Connected",
  degraded: "Degraded",
  unconfigured: "Not configured",
};

// useSettingForm / SaveBtn / Status moved to ./ui when the retention card became
// their third consumer — same behaviour, one copy.

// GC (v2.2.2) — GET /settings/vault is refused for
// anyone but a global administrator (they expose connection config), so these two
// sections must not fetch at all for an administrator of one agency: the card
// would load, 403, and show "Error: forbidden" for a rule the caller cannot fix.
// The outer component decides; the form (and its hooks) mount only when the read
// will be answered.
function GlobalOnlyCard({ title }: { title: string }) {
  return (
    <Card title={title}>
      <div role="note" style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6 }}>
        {GLOBAL_ADMIN_VIEW_ONLY} The connection is used by every agency without one of its own, and
        its settings are not shown to an administrator of one agency.
      </div>
    </Card>
  );
}

// ── Vault ────────────────────────────────────────────────────────────────────
export function VaultSection({ canWrite }: { canWrite: boolean }) {
  if (!canWrite) return <GlobalOnlyCard title="Vault" />;
  return (
    <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
      <div style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6 }}>
        The installation's Vault, used by every agency without a Vault of its own (each inside the path
        prefixes assigned on Scopes → Agencies). An agency connects its own secret store (HashiCorp Vault, OpenBao or AWS Secrets Manager) on Settings → Secret store, on
        a host listed below.
      </div>
      <VaultForm />
      <VaultAllowedHostsCard />
    </div>
  );
}

// The hosts an agency's own Vault may be on (2.5.1 SG-22): a global
// administrator's, in the general settings, as the allowed Git hosts are.
function VaultAllowedHostsCard() {
  const [general, setGeneral] = useState<Record<string, unknown> | null>(null);
  const [text, setText] = useState("");
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  useEffect(() => {
    api.GET("/settings/general").then(({ data }) => {
      if (!data) return;
      setGeneral(data as Record<string, unknown>);
      setText(((data as { vaultAllowedHosts?: string[] }).vaultAllowedHosts ?? []).join("\n"));
    });
  }, []);
  async function save() {
    if (!general) return;
    const hosts = text.split("\n").map((h) => h.trim()).filter(Boolean);
    const { error } = await api.PUT("/settings/general", { params: { header: csrfHeader }, body: { ...general, vaultAllowedHosts: hosts } as never });
    setMsg(error ? { ok: false, text: errMsg(error) } : { ok: true, text: "Saved." });
  }
  return (
    <Card title="Allowed hosts for an agency's own Vault" action={<Btn small onClick={save} disabled={!general}>Save</Btn>}>
      <div style={{ fontSize: c.fontSm, color: c.textSec, marginBottom: 8, lineHeight: 1.6 }}>
        One per line: a host name (any port) or <code style={{ fontFamily: c.mono }}>host:port</code>. With none, no agency
        can connect a Vault of its own. Taking a host off the list stops that agency's Vault being reached, and its
        Vault-backed secrets and keys fail rather than being read from this Vault. The installation's own is exempt.
      </div>
      <textarea aria-label="Allowed Vault hosts" value={text} onChange={(e) => setText(e.target.value)} rows={3} style={{ ...inputStyle(), width: 300, fontFamily: c.mono }} />
      {msg && <div role={msg.ok ? "status" : "alert"} style={{ color: msg.ok ? c.success : c.danger }}>{msg.text}</div>}
    </Card>
  );
}

function VaultForm() {
  const s = useSettingForm<VaultConfig>(() => api.GET("/settings/vault"), (body) =>
    api.PUT("/settings/vault", { params: { header: csrfHeader }, body }),
  );
  const [newSecretId, setNewSecretId] = useState("");
  const [testMsg, setTestMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const { form, patch } = s;
  // 2.5.1 SG3: an authenticated login with the connection IN FORCE (the
  // stored one, save first; the environment's while it is in force, 2.7.2).
  async function test() {
    setTestMsg(null);
    const { data, error } = await api.POST("/settings/vault/test", { params: { header: csrfHeader } });
    if (error) setTestMsg({ ok: false, text: errMsg(error) });
    else setTestMsg(data?.ok ? { ok: true, text: "The Vault accepted the login." } : { ok: false, text: `The login failed: ${data?.problem ?? "no answer"}` });
  }
  const statusColor = form?.status === "ok" ? c.success : form?.status === "degraded" ? c.warning : c.textMuted;
  // 2.7.2 (B2): the fields are always the STORED connection. The environment's
  // is in force only with the address AND an AppRole; then this card cannot
  // change what runs use, so it is read-only and says why (FX-7).
  const fromEnv = form?.source === "environment";
  const envAddrIgnored = form?.source === "stored" && !!form?.environmentAddr;
  const envReason = fromEnv ? "The environment's connection is in force; the stored one cannot be changed here while it is" : undefined;
  // CRONOMICON_VAULT_NAMESPACE is in force on its own, whichever connection is.
  const envNamespace = form?.environmentNamespace || "";

  return (
    <Card
      title="Vault"
      action={
        <div style={{ display: "flex", gap: 8 }}>
          <Btn small onClick={test} disabled={!form} title={fromEnv ? "Logs in with the connection in force: the environment's" : "Logs in with the saved connection"}>Test</Btn>
          <SaveBtn onClick={() => s.save({ ...form!, ...(newSecretId ? { secretId: newSecretId } : {}) })} saving={s.saving} saved={s.saved} disabled={!form} reason={envReason} />
        </div>
      }
    >
      {fromEnv && (
        <div style={{ marginBottom: 10 }}>
          <AlertBanner type="info">
            The connection in force comes from the environment: <code>{form?.environmentAddr}</code> with the AppRole in
            CRONOMICON_VAULT_ROLE_ID and CRONOMICON_VAULT_SECRET_ID. The status is that connection&apos;s. The values below are
            the stored connection, used only if the environment&apos;s is removed.
          </AlertBanner>
        </div>
      )}
      {envAddrIgnored && (
        <div style={{ marginBottom: 10 }}>
          <AlertBanner type="warning">
            CRONOMICON_VAULT_ADDR is set (<code>{form?.environmentAddr}</code>) without an AppRole, so it is ignored: the
            connection below is the one in use{envNamespace ? ", in the environment's namespace (below)" : ""}. Set
            CRONOMICON_VAULT_ROLE_ID and CRONOMICON_VAULT_SECRET_ID beside it to use the environment&apos;s, or remove it.
          </AlertBanner>
        </div>
      )}
      {testMsg && (
        <div role={testMsg.ok ? "status" : "alert"} style={{ marginBottom: 10, fontSize: c.fontSm, color: testMsg.ok ? c.success : c.danger }}>
          {testMsg.text}
        </div>
      )}
      <Status loading={s.loading} error={s.error} saveErr={s.saveErr} />
      {form && (
        <ReadOnlyFields readOnly={fromEnv}>
        <div style={{ fontSize: c.fontSm }}>
          <SettingRow label="Status">
            <span style={{ display: "inline-flex", alignItems: "center", gap: 6, fontSize: c.fontSm, fontWeight: 600, color: statusColor }}>
              <span style={{ width: 7, height: 7, borderRadius: "50%", background: statusColor }} />
              {VAULT_STATUS[form.status ?? "unconfigured"] ?? "Not configured"}
            </span>
          </SettingRow>
          <SettingRow label="Vault Address">
            <input value={form.addr ?? ""} onChange={(e) => patch({ addr: e.target.value })} placeholder="https://vault.internal:8200" style={wide()} />
          </SettingRow>
          <SettingRow label="Auth Method">
            <select value={form.authMethod ?? "approle"} onChange={(e) => patch({ authMethod: e.target.value as VaultConfig["authMethod"] })} style={{ ...inputStyle(), width: 160, cursor: "pointer" }}>
              <option value="approle">approle</option>
              <option value="token">token</option>
            </select>
          </SettingRow>
          {form.authMethod !== "token" && (
            <SettingRow label="Role ID">
              <input value={form.roleId ?? ""} onChange={(e) => patch({ roleId: e.target.value })} style={wide()} />
            </SettingRow>
          )}
          {/* One write-only field, two meanings: the AppRole secret_id, or the Vault
              token itself. The server stores both in the same slot and clears it when
              the auth method changes, so say that rather than let a stale credential
              look like it still applies. */}
          <SettingRow
            label={form.authMethod === "token" ? "Token" : "Secret ID"}
            hint={`Never returned on read. Leave blank to keep the current ${form.authMethod === "token" ? "token" : "value"}. Changing the auth method requires entering it again.`}
          >
            <input type="password" value={newSecretId} onChange={(e) => setNewSecretId(e.target.value)} placeholder={form.secretIdSet ? "•••• (set)" : "not set"} style={wide()} />
          </SettingRow>
          <SettingRow
            label="Namespace"
            hint={
              envNamespace
                ? `In force: ${envNamespace}, from CRONOMICON_VAULT_NAMESPACE, whichever connection is in use. The stored namespace here is not used while it is set.`
                : "Vault Enterprise namespace (optional)"
            }
            last
          >
            <input value={form.namespace ?? ""} onChange={(e) => patch({ namespace: e.target.value || null })} disabled={!!envNamespace} style={wide()} />
          </SettingRow>
        </div>
        </ReadOnlyFields>
      )}
    </Card>
  );
}

// ── Log Storage ──────────────────────────────────────────────────────────────
// SL-5 (the s3-logging plan). `backend: s3` is "local + S3 archive":
// local disk stays the only write target during a run, and a scheduled sync
// copies sealed logs to the bucket afterwards. The card names that contract in
// the dropdown, states the exposure the timetable creates (logs completed since
// the last sync exist only on this host's disk), and offers Sync now — disabled
// with the reason, never hidden (FX-7).
//
// Sync presets are seconds on the wire; "Daily at…" reveals an HH:MM input
// that is UTC, and the label says so (the AR-scheduler seam: name the zone,
// never leave the offset silent).
const SYNC_PRESETS: { value: string; label: string }[] = [
  { value: "300", label: "Every 5 minutes" },
  { value: "900", label: "Every 15 minutes" },
  { value: "3600", label: "Every hour" },
  { value: "21600", label: "Every 6 hours" },
  { value: "daily", label: "Daily at…" },
];

type LogSync = NonNullable<LogStorageConfig["sync"]>;

// The select's value for a stored timetable. An interval outside the presets
// (a hand-set 120s, or the server's clamp) is shown as the nearest preset at or
// above it, so the control never renders blank; saving then writes that preset.
function syncSelectValue(sync?: LogSync | null): string {
  if (!sync) return "900";
  if (sync.mode === "daily") return "daily";
  const secs = sync.intervalSeconds ?? 900;
  for (const p of SYNC_PRESETS) {
    if (p.value !== "daily" && Number(p.value) >= secs) return p.value;
  }
  return "21600";
}

// `canWrite` — global administrator for configureApp (GC, v2.2.2). The read is
// open to every session, so an administrator of one agency still sees the
// backend, the archive status and the usage; Save and Sync now are disabled with
// the reason.
export function LogStorageSection({ canWrite }: { canWrite: boolean }) {
  const why = globalOnly(canWrite);
  const s = useSettingForm<LogStorageConfig>(() => api.GET("/settings/log-storage"), (body) =>
    api.PUT("/settings/log-storage", { params: { header: csrfHeader }, body }),
  );
  const [newKey, setNewKey] = useState("");
  const [syncing, setSyncing] = useState(false);
  const [syncMsg, setSyncMsg] = useState<string | null>(null);
  const { form, patch } = s;

  function buildBody(): LogStorageConfig {
    if (form?.backend === "s3" && newKey) return { ...form, s3: { ...form.s3, secretKey: newKey } };
    return form!;
  }

  const sync: LogSync = form?.sync ?? { mode: "interval", intervalSeconds: 900 };
  const setSyncPreset = (v: string) => {
    if (v === "daily") patch({ sync: { ...sync, mode: "daily", at: sync.at ?? "02:00" } });
    else patch({ sync: { ...sync, mode: "interval", intervalSeconds: Number(v) } });
  };

  const isS3 = form?.backend === "s3";
  const archive = form?.archive;
  // Sync now gates on what the SERVER holds, not the unsaved form: a backend
  // switched in the dropdown but not yet saved has no store to sync with.
  const savedS3 = s.data?.backend === "s3" && !s.saving;
  // The permission comes first: it is the one reason the caller cannot clear.
  const syncReason = why
    ? why
    : !isS3
      ? "Select the S3 archive backend and save first"
      : archive?.inProgress
        ? "A sync is running"
        : !savedS3
          ? "Save the S3 settings first"
          : "";

  async function syncNow() {
    setSyncing(true);
    setSyncMsg(null);
    const { error: err, response } = await api.POST("/settings/log-storage/sync", { params: { header: csrfHeader } });
    setSyncing(false);
    if (err) setSyncMsg(response?.status === 409 ? "A sync is already running." : `Sync failed: ${errMsg(err)}`);
    else setSyncMsg("Sync started. Refresh the card to follow it.");
    s.refetch();
  }

  return (
    <Card title="Log Storage" action={<SaveBtn onClick={() => s.save(buildBody())} saving={s.saving} saved={s.saved} disabled={!form} reason={why} />}>
      <Status loading={s.loading} error={s.error} saveErr={s.saveErr} />
      {form && (
        <div style={{ fontSize: c.fontSm }}>
          <ReadOnlyFields readOnly={!canWrite}>
          <SettingRow label="Backend">
            <select value={form.backend ?? "local"} onChange={(e) => patch({ backend: e.target.value as LogStorageConfig["backend"] })} style={{ ...inputStyle(), width: 200, cursor: "pointer" }}>
              <option value="local">Local volume</option>
              <option value="s3">Local + S3 archive</option>
            </select>
          </SettingRow>
          <SettingRow
            label="Storage Path"
            hint="Applies immediately — the next run writes here, no restart. Runs already in progress finish writing to the old path, and existing logs are not moved."
            last={!isS3}
          >
            <input value={form.local?.path ?? ""} onChange={(e) => patch({ local: { ...form.local, path: e.target.value } })} placeholder="/var/lib/cronomicon/logs" style={wide()} />
          </SettingRow>
          {isS3 && (
            <>
              <SettingRow label="Endpoint" hint="host[:port]. Leave empty for AWS S3 in the region below.">
                <input value={form.s3?.endpoint ?? ""} onChange={(e) => patch({ s3: { ...form.s3, endpoint: e.target.value } })} placeholder="minio.internal:9000" style={wide()} />
              </SettingRow>
              <SettingRow label="Use SSL" hint="Off for a plain-HTTP MinIO on the LAN.">
                <Toggle on={form.s3?.useSsl ?? true} disabled={!canWrite} onChange={() => patch({ s3: { ...form.s3, useSsl: !(form.s3?.useSsl ?? true) } })} />
              </SettingRow>
              {(form.s3?.useSsl ?? true) && (
                <SettingRow label="CA Bundle" hint="For a private S3 node signed by an internal CA: paste the PEM certificate(s) to trust. Leave empty to use the host's trust store. Takes effect on save, no restart.">
                  <textarea
                    aria-label="CA bundle (PEM)"
                    value={form.s3?.caPem ?? ""}
                    onChange={(e) => patch({ s3: { ...form.s3, caPem: e.target.value } })}
                    placeholder={"-----BEGIN CERTIFICATE-----\n…"}
                    rows={4}
                    spellCheck={false}
                    style={{ ...inputStyle(), width: 280, fontFamily: c.mono, fontSize: c.fontXs, resize: "vertical" }}
                  />
                </SettingRow>
              )}
              <SettingRow label="Bucket">
                <input value={form.s3?.bucket ?? ""} onChange={(e) => patch({ s3: { ...form.s3, bucket: e.target.value } })} style={wide()} />
              </SettingRow>
              <SettingRow label="Region" hint="Required when Endpoint is empty.">
                <input value={form.s3?.region ?? ""} onChange={(e) => patch({ s3: { ...form.s3, region: e.target.value } })} style={{ ...inputStyle(), width: 160 }} />
              </SettingRow>
              <SettingRow label="Key Prefix">
                <input value={form.s3?.prefix ?? ""} onChange={(e) => patch({ s3: { ...form.s3, prefix: e.target.value } })} placeholder="cronomicon/" style={wide()} />
              </SettingRow>
              <SettingRow label="Access Key" hint="Leave both keys empty to use the host's AWS credentials (env, profile, or IAM role).">
                <input value={form.s3?.accessKey ?? ""} onChange={(e) => patch({ s3: { ...form.s3, accessKey: e.target.value } })} style={wide()} />
              </SettingRow>
              <SettingRow label="Secret Key" hint="Leave blank to keep the current value.">
                <input type="password" value={newKey} onChange={(e) => setNewKey(e.target.value)} placeholder="•••• (set)" style={wide()} />
              </SettingRow>
              <SettingRow
                label="Sync"
                hint="Logs completed since the last sync exist only on this host's disk. Syncs never overlap — a shorter interval is safe; it just runs more often."
                last
              >
                <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                  <select aria-label="Sync schedule" value={syncSelectValue(sync)} onChange={(e) => setSyncPreset(e.target.value)} style={{ ...inputStyle(), width: 180, cursor: "pointer" }}>
                    {SYNC_PRESETS.map((p) => (
                      <option key={p.value} value={p.value}>
                        {p.label}
                      </option>
                    ))}
                  </select>
                  {sync.mode === "daily" && (
                    <>
                      {/* A text field, not type="time": the native picker renders in the
                          BROWSER's locale (a 12-hour "02:00 AM" in en-US) for a value that is
                          24-hour UTC, and it clips at this width. The server validates HH:MM. */}
                      <input
                        aria-label="Daily sync time (UTC)"
                        value={sync.at ?? "02:00"}
                        onChange={(e) => patch({ sync: { ...sync, at: e.target.value } })}
                        placeholder="HH:MM"
                        maxLength={5}
                        style={{ ...inputStyle(), width: 72, fontFamily: c.mono, fontVariantNumeric: "tabular-nums", textAlign: "center" }}
                      />
                      <span style={{ color: c.textSec, fontSize: c.fontXs }}>UTC</span>
                    </>
                  )}
                </div>
              </SettingRow>
            </>
          )}
          </ReadOnlyFields>
          {(isS3 || (archive?.count ?? 0) > 0) && (
            <LogArchiveStatusLine archive={archive} syncing={syncing} reason={syncReason} onSync={syncNow} message={syncMsg} />
          )}
          {form.stats && <LogStorageUsage stats={form.stats} archive={archive} />}
        </div>
      )}
    </Card>
  );
}

type LogArchive = NonNullable<LogStorageConfig["archive"]>;

// The archive tier's status and the Sync now button. `reason` non-empty means
// the button is disabled and the tooltip says why (FX-7: a precondition
// disables with an explanation; only irrelevance hides — and this line is only
// rendered when the tier is on or still holds objects).
function LogArchiveStatusLine({
  archive,
  syncing,
  reason,
  onSync,
  message,
}: {
  archive?: LogArchive | null;
  syncing: boolean;
  reason: string;
  onSync: () => void;
  message: string | null;
}) {
  const last = archive?.lastSyncFinishedAt
    ? `Last sync ${fmtDateTime(archive.lastSyncFinishedAt)}`
    : archive?.lastSyncStartedAt
      ? `Sync started ${fmtDateTime(archive.lastSyncStartedAt)}`
      : "Never synced";
  const pending = archive?.pending ?? 0;
  return (
    <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12, padding: "12px 0 0", fontSize: c.fontXs, color: c.textMuted }}>
      <div style={{ lineHeight: 1.7 }}>
        <div>
          {archive?.inProgress ? "Sync running" : last}
          {" · "}
          {pending === 0 ? "nothing pending" : `${pending} pending`}
        </div>
        {archive?.lastSyncError && <div style={{ color: c.danger }}>Last error: {archive.lastSyncError}</div>}
        {message && (
          <div role="status" aria-live="polite" style={{ color: c.textSec }}>
            {message}
          </div>
        )}
      </div>
      <Btn small onClick={onSync} disabled={!!reason || syncing} title={reason || "Run one archive sync now"}>
        {syncing ? "Starting…" : "Sync now"}
      </Btn>
    </div>
  );
}

// ── Log storage usage (LU-11) ────────────────────────────────────────────────
// The headline used to be a single "N log files · X" that silently counted the
// process log, its rotated generations and the per-folder sidecars alongside run
// output. An operator asking "what is filling my disk?" got a number that could
// not distinguish 5 GB of run history from one runaway process log.
//
// So: run logs stay the headline (that is the number that tracks the retention
// window), and every other class is listed underneath — but only when it is
// actually present, so a deployment with no audit log doesn't read a permanent
// "Audit log 0 B" that looks like something is broken.
//
// SL-5: the archived tier is listed beneath a Rule, apart from the disk classes,
// because it is not part of the on-disk total and must not read as if it were.
type LogStats = NonNullable<LogStorageConfig["stats"]>;
type LogClass = NonNullable<NonNullable<LogStats["classes"]>[keyof NonNullable<LogStats["classes"]>]>;

function LogStorageUsage({ stats, archive }: { stats: LogStats; archive?: LogArchive | null }) {
  const cls = stats.classes ?? {};
  const others: { label: string; v?: LogClass }[] = [
    { label: "Process log", v: cls.processLog },
    { label: "Audit log", v: cls.auditLog },
    { label: "Other", v: cls.other },
  ];
  const present = others.filter((o) => (o.v?.fileCount ?? 0) > 0);
  const archived = archive && (archive.count ?? 0) > 0 ? archive : null;

  return (
    <div style={{ marginTop: 12, fontSize: c.fontXs, color: c.textMuted, lineHeight: 1.7 }}>
      <div>
        {stats.fileCount ?? 0} run logs · {fmtBytes(cls.runLogs?.totalSizeBytes ?? stats.totalSizeBytes)}
        {stats.oldestLogAt
          ? ` · oldest ${fmtInAppZone(stats.oldestLogAt, { year: "numeric", month: "numeric", day: "numeric" })}`
          : ""}
      </div>
      {present.length > 0 && (
        <div>
          {present.map((o, i) => (
            <span key={o.label}>
              {i > 0 ? " · " : ""}
              {o.label} {fmtBytes(o.v?.totalSizeBytes)}
            </span>
          ))}
          {" · "}
          <strong>{fmtBytes(stats.totalSizeBytes)}</strong> total
        </div>
      )}
      {archived && (
        <>
          <Rule style={{ margin: "6px 0" }} />
          <div>
            Archived (S3) {archived.count} run logs · {fmtBytes(archived.bytes)}
          </div>
        </>
      )}
    </div>
  );
}

// ── Observability ────────────────────────────────────────────────────────────
export function ObservabilitySection({ canWrite }: { canWrite: boolean }) {
  const why = globalOnly(canWrite);
  const s = useSettingForm<ObservabilityConfig>(() => api.GET("/settings/observability"), (body) =>
    api.PUT("/settings/observability", { params: { header: csrfHeader }, body }),
  );
  const [newToken, setNewToken] = useState("");
  const { form, patch } = s;

  return (
    <Card title="Observability" action={<SaveBtn onClick={() => s.save({ ...form!, ...(newToken ? { bearerToken: newToken } : {}) })} saving={s.saving} saved={s.saved} disabled={!form} reason={why} />}>
      <Status loading={s.loading} error={s.error} saveErr={s.saveErr} />
      {form && (
        <ReadOnlyFields readOnly={!canWrite}>
        <div style={{ fontSize: c.fontSm }}>
          <SettingRow label="Metrics Enabled" hint="Let Prometheus scrape metrics from the path below. While this is off, that path returns 404.">
            <Toggle on={form.enabled ?? false} disabled={!canWrite} onChange={() => patch({ enabled: !form.enabled })} />
          </SettingRow>
          {/* VU-16: the restart caveat is not guessable from the field. The
              enabled/auth gate is read per scrape, but the path is resolved once
              at startup (settings.ResolveMetricsPath, wired in api/router.go). */}
          <SettingRow label="Metrics Path" hint="Takes effect after a restart.">
            <input value={form.path ?? "/metrics"} onChange={(e) => patch({ path: e.target.value })} style={{ ...inputStyle(), width: 160 }} />
          </SettingRow>
          <SettingRow label="Auth Type">
            <select value={form.authType ?? "none"} onChange={(e) => patch({ authType: e.target.value as ObservabilityConfig["authType"] })} style={{ ...inputStyle(), width: 160, cursor: "pointer" }}>
              <option value="none">None</option>
              <option value="bearer">Bearer token</option>
            </select>
          </SettingRow>
          {form.authType === "bearer" && (
            <SettingRow label="Bearer Token" hint="Masked on read. Leave blank to keep the current value." last>
              <input type="password" value={newToken} onChange={(e) => setNewToken(e.target.value)} placeholder="•••• (set)" style={wide()} />
            </SettingRow>
          )}
        </div>
        </ReadOnlyFields>
      )}
    </Card>
  );
}

function fmtBytes(n?: number): string {
  if (!n) return "0 B";
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v.toFixed(i ? 1 : 0)} ${u[i]}`;
}
