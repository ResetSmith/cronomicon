import { useEffect, useState } from "react";
import { api } from "../../api/client";
import { c } from "../../theme";
import { GLOBAL_AGENCY, agenciesFor, useMyAccess } from "../../api/access";
import { useAgencyOptional } from "../../agency";
import { useGet } from "../../hooks";
import { Card, SaveBtn, csrfHeader, errMsg } from "./ui";
import { agencyLabel } from "../../globalName";

// "Refuse runners without memory-backed storage" (2.5.7 RK-10, question 233):
// an agency's switch (the Agency group), and the installation's override a
// global administrator sets to refuse for every agency (the Installation
// group). Nothing forces an agency to accept such runners. What the switch does
// is said where it is set, and what it does not: a runner's report is its own
// word, and the files a play or a job writes itself are not Cronomicon's.

const WHAT =
  "When on, a run that is handed an SSH key or a secret file goes only to a runner that reports memory-backed " +
  "storage (a tmpfs, such as /dev/shm under the installed unit), and that runner writes them to memory or not at all. " +
  "A runner that reports disk, or has not said, still takes every other run. Runners show what they report on the " +
  "Runners page.";

const NOT_PROMISED =
  "It covers the keys and secret files Cronomicon writes. It does not cover files Ansible, Terraform or the job write " +
  "themselves, swap, or a runner that misreports its storage.";

function Switch({ id, checked, disabled, onChange, label }: { id: string; checked: boolean; disabled: boolean; onChange: (v: boolean) => void; label: string }) {
  return (
    <label htmlFor={id} style={{ display: "flex", gap: 8, alignItems: "center", fontSize: c.fontSm, fontWeight: 600 }}>
      <input id={id} type="checkbox" checked={checked} disabled={disabled} onChange={(e) => onChange(e.target.checked)} />
      {label}
    </label>
  );
}

/** The agency in use's switch, with the installation's override shown beside it. */
export function RunnerStorageSection({ isGlobal }: { isGlobal: boolean }) {
  const ag = useAgencyOptional();
  const access = useMyAccess();
  const mine = agenciesFor(access ?? null, "configureApp");
  const agency = ag?.agency ?? (mine.length === 1 ? mine[0].id : "");
  const agencyName = ag?.agencyName ?? (agency ? agencyLabel(agency, mine.find((a) => a.id === agency)?.name) : "");
  const known = isGlobal || access != null;
  const why =
    !known || !agency || isGlobal || mine.some((a) => a.id === agency) ? "" : `Only ${agencyName}'s administrators can change its runner storage rule.`;

  const [bump, setBump] = useState(0);
  const q = useGet<{ refuseDiskStorage?: boolean; installationRefuses?: boolean; effective?: boolean }>(
    () =>
      agency && agency !== GLOBAL_AGENCY
        ? api.GET("/agencies/{agencyId}/runner-storage", { params: { path: { agencyId: agency } } })
        : Promise.resolve({ data: undefined }),
    [agency, bump],
  );
  const stored = !!q.data?.refuseDiskStorage;
  const [value, setValue] = useState(false);
  const [saving, setSaving] = useState(false);
  const [saved, setSaved] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  useEffect(() => setValue(stored), [stored]);

  if (!agency || agency === GLOBAL_AGENCY) {
    return (
      <Card title="Runner storage">
        <div style={{ fontSize: c.fontSm, color: c.textSec }}>
          Each agency sets its own rule. Switch to an agency to see or change it; the built-in administration agency runs nothing.
        </div>
      </Card>
    );
  }

  async function save() {
    setSaving(true);
    setErr(null);
    const { error } = await api.PUT("/agencies/{agencyId}/runner-storage", {
      params: { path: { agencyId: agency }, header: csrfHeader },
      body: { refuseDiskStorage: value },
    });
    setSaving(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setSaved(true);
    window.setTimeout(() => setSaved(false), 1500);
    setBump((b) => b + 1);
  }

  return (
    <Card title="Runner storage">
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        <div style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6 }}>{WHAT}</div>
        <Switch
          id="refuse-disk-storage"
          checked={value}
          disabled={!!why || q.loading}
          onChange={setValue}
          label={`Refuse runners without memory-backed storage for ${agencyName}'s runs`}
        />
        {q.data?.installationRefuses && (
          <div role="note" style={{ fontSize: c.fontSm, color: c.warning }}>
            A global administrator refuses such runners for every agency, so {agencyName}'s runs are refused them whatever this
            switch says.
          </div>
        )}
        <div style={{ fontSize: c.fontXs, color: c.textMuted, lineHeight: 1.6 }}>{NOT_PROMISED}</div>
        <div>
          <SaveBtn onClick={save} saving={saving} saved={saved} disabled={value === stored} reason={why} />
        </div>
        {why && <div style={{ fontSize: c.fontXs, color: c.textMuted }}>{why}</div>}
        {(err || q.error) && <div style={{ fontSize: c.fontSm, color: c.danger }}>{err ?? q.error}</div>}
      </div>
    </Card>
  );
}

/** The installation's override: refuse for every agency. */
export function InstallationRunnerStorageSection({ canWrite }: { canWrite: boolean }) {
  const [bump, setBump] = useState(0);
  const q = useGet<{ refuseDiskStorage?: boolean }>(() => api.GET("/settings/runner-storage"), [bump]);
  const stored = !!q.data?.refuseDiskStorage;
  const [value, setValue] = useState(false);
  const [saving, setSaving] = useState(false);
  const [saved, setSaved] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  useEffect(() => setValue(stored), [stored]);

  async function save() {
    setSaving(true);
    setErr(null);
    const { error } = await api.PUT("/settings/runner-storage", { params: { header: csrfHeader }, body: { refuseDiskStorage: value } });
    setSaving(false);
    if (error) {
      setErr(errMsg(error));
      return;
    }
    setSaved(true);
    window.setTimeout(() => setSaved(false), 1500);
    setBump((b) => b + 1);
  }

  return (
    <Card title="Runner storage">
      <div style={{ display: "flex", flexDirection: "column", gap: 10 }}>
        <div style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6 }}>{WHAT}</div>
        <Switch
          id="refuse-disk-storage-everywhere"
          checked={value}
          disabled={!canWrite || q.loading}
          onChange={setValue}
          label="Refuse runners without memory-backed storage for every agency"
        />
        <div style={{ fontSize: c.fontSm, color: c.textSec }}>
          Off, each agency's own switch decides (Settings → Runner storage in the agency). On, every agency's runs are refused
          such runners, whatever its switch says.
        </div>
        <div style={{ fontSize: c.fontXs, color: c.textMuted, lineHeight: 1.6 }}>{NOT_PROMISED}</div>
        <div>
          <SaveBtn onClick={save} saving={saving} saved={saved} disabled={value === stored} reason={canWrite ? "" : "A global administrator's to change."} />
        </div>
        {(err || q.error) && <div style={{ fontSize: c.fontSm, color: c.danger }}>{err ?? q.error}</div>}
      </div>
    </Card>
  );
}
