import { useState } from "react";
import { Link } from "react-router-dom";
import { api, errMsg } from "../../api/client";
import { useAgencyOptional } from "../../agency";
import { globalAgencyName } from "../../globalName";
import type { components } from "../../api/schema";
import { useGet } from "../../hooks";
import { c } from "../../theme";
import { Btn, ExpandChevron, InlineLoading, Pager, SectionLabel, fieldLabelStyle, usePager, type PagerState, Section } from "../../components/ui";
import { detailBoxStyle } from "./ui";
import { fmtStampFull } from "../../utils/datetime";
import { count } from "../../utils/words";

type RowUsage = components["schemas"]["RowUsage"];

// A stored secret's or an SSH key's Usage (2.5.1 SG2.4): what refers to it,
// which runs used it, and what was done to it and by whom. The references are
// the ones the dispatch resolver would give THIS row (a job of another agency
// binding the same name is that agency's row's, not this one's). Someone
// outside the agency is marked, global administrators included, because that
// is what an agency reviews its secrets for.

const VIA: Record<string, string> = {
  binding: "binds it",
  become: "become password",
  connectAs: "connects as it",
  host: "host record",
  override: "per-run reference",
  connect_as: "connect-as",
  host_auth: "host connection",
  bastion_auth: "bastion connection", // history: a run before 2.6.0 removed bastions
  test: "connection test",
  vault_password: "Ansible Vault password",
};

const RELATION: Record<string, string | undefined> = {
  global_admin: "Global administrator",
  outside: "Outside the agency",
};

// The agency in use's secrets report (2.5.1 SG2.5, SG-15): every stored secret
// and SSH key it owns, with each Usage in one CSV row, for the agency to hand
// to its own auditors. No values. Hidden on the overview and outside the
// agency switcher (a test, the login screen): it is one agency's.
export function SecretsReportButton() {
  const ctx = useAgencyOptional();
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  if (!ctx || ctx.onOverview || !ctx.agency) return null;
  const agency = ctx.agency;
  const download = async () => {
    setBusy(true);
    setErr(null);
    const { data, error } = await api.GET("/agencies/{agencyId}/secrets-report", {
      params: { path: { agencyId: agency }, query: { format: "csv" } },
      parseAs: "blob",
    });
    setBusy(false);
    if (error || !data) {
      setErr(error ? errMsg(error) : "the report could not be made");
      return;
    }
    const url = URL.createObjectURL(data as unknown as Blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `secrets-report-${agency}.csv`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  };
  return (
    <Btn onClick={() => void download()} disabled={busy} title={err ?? `Every secret and SSH key of ${ctx.agencyName}: references, uses, reveals and changes by anyone outside it. No values.`}>
      {busy ? "Working…" : "Download report"}
    </Btn>
  );
}

type HeldItem = { kind: "secret" | "key"; id: string; name: string; scope?: string };

// Held by Global (2.5.1 SG2.6, SG-16): the agency in use's former secrets or
// keys that several agencies shared before 2.3.0 and Global still holds. Since
// 2.4.0 only Global's runs used them, and since 2.5.3 the built-in agency runs
// nothing, so no run does; the agency sees them, and their Usage, read only. Nothing renders when there are none,
// on the overview, or outside the switcher.
export function HeldByGlobal({ kind }: { kind: "secret" | "key" }) {
  const ctx = useAgencyOptional();
  const agency = ctx && !ctx.onOverview ? ctx.agency : "";
  const q = useGet<{ items: HeldItem[] }>(
    () => (agency ? api.GET("/agencies/{agencyId}/held-by-global", { params: { path: { agencyId: agency } } }) : Promise.resolve({ data: { items: [] } })),
    [agency],
  );
  const [open, setOpen] = useState<string | null>(null);
  const items = (q.data?.items ?? []).filter((i) => i.kind === kind);
  if (!agency || items.length === 0) return null;
  const noun = kind === "secret" ? "secret" : "SSH key";
  const central = globalAgencyName();
  return (
    <div style={{ ...detailBoxStyle(), marginBottom: 16 }} aria-label={`Held by ${central}`}>
      <SectionLabel>Held by {central}</SectionLabel>
      <div style={{ color: c.textSec, fontSize: c.fontSm, lineHeight: 1.6, marginBottom: 8 }}>
        These were shared with {ctx?.agencyName ?? "this agency"} before 2.3.0. {central} holds them, and {central} runs
        nothing, so no run uses them: your agency's runs do not. A global administrator can give one to your agency (Move
        agency); until then, create your own {noun} if your jobs need one.
      </div>
      {items.map((it) => (
        <div key={it.id} style={{ borderTop: `1px solid ${c.borderLight}`, padding: "6px 0" }}>
          <button
            type="button"
            onClick={() => setOpen(open === it.id ? null : it.id)}
            aria-expanded={open === it.id}
            style={{ background: "none", border: "none", padding: 0, cursor: "pointer", color: c.text, fontSize: c.fontSm, fontWeight: 600 }}
          >
            <ExpandChevron open={open === it.id} /> {it.name}
            {it.scope ? <span style={{ color: c.textMuted, fontWeight: 400 }}> (scope {it.scope})</span> : null}
          </button>
          {open === it.id && <RowUsagePanel kind={kind} id={it.id} />}
        </div>
      ))}
    </div>
  );
}

export function RowUsagePanel({ kind, id }: { kind: "secret" | "key"; id: string }) {
  const q = useGet<RowUsage>(
    () =>
      kind === "secret"
        ? api.GET("/env-secrets/{secretId}/usage", { params: { path: { secretId: id } } })
        : api.GET("/ssh/credentials/{credentialId}/usage", { params: { path: { credentialId: id } } }),
    [kind, id],
  );
  // 2.6.2 — a list here grows with the installation (every host record that
  // names a key; a hundred changes), so each is read a page at a time.
  const refsPager = usePager(USAGE_PAGE);
  const changesPager = usePager(USAGE_PAGE);
  if (q.loading && !q.data) return <InlineLoading what="usage" />;
  if (q.error || !q.data) return <div style={{ color: c.danger, fontSize: c.fontSm }}>Could not read the usage: {q.error ?? "no data"}</div>;
  // A partial answer (an older server, a test's mock) shows as empty lists.
  const u = {
    references: q.data.references ?? [],
    recent: q.data.recent ?? [],
    changes: q.data.changes ?? [],
    uses: q.data.uses ?? { days7: 0, days30: 0, days90: 0 },
    // A key's host records of agencies the reader does not read:
    // counted by the server, never named (2.5.1 review A3).
    others: q.data.otherAgencyRecords ?? 0,
  };
  const muted = { color: c.textMuted, fontSize: c.fontSm } as const;
  const refs = pageOf(u.references, refsPager);
  const changes = pageOf(u.changes, changesPager);

  return (
    <div role="group" aria-label="Usage">
      <Section
        title="Usage"
        collapseId={`${kind}s.usage`}
        unset={u.references.length === 0 && u.others === 0 && u.recent.length === 0 && u.uses.days90 === 0 && "Nothing uses it"}
      >
      <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(min(300px, 100%), 1fr))", gap: "18px 40px" }}>
        <div>
          <div style={fieldLabelStyle("0 0 4px")}>Referred to by</div>
          {u.references.length === 0 && u.others === 0 && <div style={muted}>Nothing refers to it.</div>}
          {u.references.length > 0 && (
            <ul style={{ margin: 0, paddingLeft: 18, fontSize: c.fontSm }}>
              {refs.rows.map((r) => (
                <li key={`${r.via}:${r.ownerKind}:${r.ownerId}`}>
                  {r.ownerKind === "job" ? <Link style={{ color: c.primary }} to={`/runs?jobUid=${encodeURIComponent(r.ownerId)}`} title="Its runs in History">{r.name}</Link> : r.name}{" "}
                  <span style={{ color: c.textMuted }}>
                    ({r.ownerKind}
                    {r.scope ? `, scope ${r.scope}` : ""}, {VIA[r.via] ?? r.via}
                    {r.as ? `, as ${r.as}` : ""})
                  </span>
                </li>
              ))}
            </ul>
          )}
          {u.references.length > USAGE_PAGE && <Pager pager={refsPager} page={refs.page} total={u.references.length} noun="references" sizes={[USAGE_PAGE]} />}
          {u.others > 0 && (
            <div style={muted}>
              {count(u.others, "host record")} of other agencies, not named here.
            </div>
          )}
        </div>

        <div>
          <div style={fieldLabelStyle("0 0 4px")}>
            Used by runs{" "}
            <span style={{ marginLeft: 6, fontWeight: 400, letterSpacing: 0, textTransform: "none", fontFamily: c.mono, fontVariantNumeric: "tabular-nums" }}>
              {u.uses.days7} in 7 days · {u.uses.days30} in 30 · {u.uses.days90} in 90
            </span>
          </div>
          {u.recent.length === 0 ? (
            <div style={muted}>No run has used it in the recorded window.</div>
          ) : (
            <ul style={{ margin: 0, paddingLeft: 18, fontSize: c.fontSm }}>
              {u.recent.map((r) => (
                <li key={`${r.traceId}:${r.via}`}>
                  <span style={{ fontFamily: c.mono, fontVariantNumeric: "tabular-nums", color: c.textSec }}>{fmtStampFull(r.at)}</span>{" "}
                  {r.via === "test" ? (
                    // 2.5.7 RK-8: a connection test, not a run — History knows no such trace.
                    <span>
                      Connection test{r.testedBy ? ` by ${r.testedBy}` : ""} on <Link style={{ color: c.primary }} to="/runners">{r.runnerName || "a runner"}</Link>
                      {r.testResult ? ` — ${r.testResult.replace(/_/g, " ")}` : ""}
                    </span>
                  ) : (
                    <Link style={{ color: c.primary }} to={`/runs?trace=${encodeURIComponent(r.traceId)}`}>{r.jobName || r.traceId}</Link>
                  )}
                  <span style={{ color: c.textMuted }}>
                    {" "}
                    ({VIA[r.via] ?? r.via}
                    {r.runnerName && r.via !== "test" ? `, on ${r.runnerName}` : ""}
                    {r.scope ? `, scope ${r.scope}` : ""})
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>

        <div>
          <div style={fieldLabelStyle("0 0 4px")}>Changes</div>
          {u.changes.length === 0 ? (
            <div style={muted}>No change recorded.</div>
          ) : (
            <ul style={{ margin: 0, paddingLeft: 18, fontSize: c.fontSm }}>
              {changes.rows.map((ch, i) => {
                const mark = ch.actorRelation ? RELATION[ch.actorRelation] : undefined;
                return (
                  <li key={`${ch.at}:${i}`}>
                    <span style={{ fontFamily: c.mono, fontVariantNumeric: "tabular-nums", color: c.textSec }}>{fmtStampFull(ch.at)}</span> {ch.action} by{" "}
                    {ch.actor}
                    {mark && (
                      <span
                        style={{
                          marginLeft: 6,
                          fontSize: c.fontXs,
                          color: c.warning,
                          border: `1px solid ${c.warning}`,
                          borderRadius: c.radiusChip,
                          padding: "0 4px",
                        }}
                      >
                        {mark}
                      </span>
                    )}
                    {ch.actingAgency ? <span style={{ color: c.textMuted }}> (acting in {ch.actingAgency})</span> : null}
                  </li>
                );
              })}
            </ul>
          )}
          {u.changes.length > USAGE_PAGE && <Pager pager={changesPager} page={changes.page} total={u.changes.length} noun="changes" sizes={[USAGE_PAGE]} />}
          {/* The server sends the latest 100 (usageChangesLimit) and no count of the rest. */}
          {u.changes.length >= CHANGES_SENT && (
            <div role="note" style={{ ...muted, fontSize: c.fontXs, marginTop: 4 }}>
              These are the latest {CHANGES_SENT} changes. Older ones are in History → Change Log.
            </div>
          )}
        </div>
      </div>
      </Section>
    </div>
  );
}

/** How many of a usage list are shown at once. */
const USAGE_PAGE = 25;
/** The most changes the server sends for one row (api `usageChangesLimit`). */
const CHANGES_SENT = 100;

/** One page of a list, the page held inside the list when it has shrunk. */
function pageOf<T>(items: T[], pager: PagerState): { rows: T[]; page: number } {
  const page = Math.min(pager.page, Math.max(0, Math.ceil(items.length / pager.pageSize) - 1));
  return { rows: items.slice(page * pager.pageSize, (page + 1) * pager.pageSize), page };
}
