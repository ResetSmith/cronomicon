import { InstallationRunnerStorageSection, RunnerStorageSection } from "./settings/RunnerStorage";
import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { c } from "../theme";
import { InlineLoading } from "../components/ui";
import { accessChip } from "../components/UserMenu";
import { api, fetchCapabilities, type Capabilities } from "../api/client";
import { useGet } from "../hooks";
import { useMyAccess } from "../api/access";
import { GeneralSection } from "./settings/General";
import { InstallationFreezeCard } from "./settings/InstallationFreeze";
import { NotificationsSection } from "./settings/Notifications";
import { AlertsSection } from "./settings/Alerts";
import { SshTargetsSection } from "./settings/SshTargets";
import { UsersAccessSection } from "./settings/UsersAccess";
import { AuditComplianceSection, AuditExportSection } from "./settings/AuditCompliance";
import { ServiceAccountsSection } from "./settings/ServiceAccounts";
import { RecycleBinSection } from "./settings/RecycleBin";
import { VaultSection, LogStorageSection, ObservabilitySection } from "./settings/Integrations";
import { RepositoriesSection } from "./settings/Repositories";
import { LocalRunnerSection } from "./settings/LocalRunner";
import { BackupsSection } from "./settings/Backups";
import { AgencyVaultSection } from "./settings/AgencyVault";
import { SshCertificatesSection } from "./settings/SshCertificates";
import { TimezoneAlert } from "./settings/TimezoneAlert";
import { CentralGate, useCentralHolds, useInCentral } from "../components/CentralRunsNothing";

// Settings — two groups since v2.3.0 (LR-86).
//
//   INSTALLATION — what only a global administrator changes: General, the
//   notification relay, the GitLab and Vault connections, Observability, Log
//   Storage, Audit & Compliance. It is not shown to anyone else. Until 2.3.0 an
//   administrator of one agency saw every one of these read-only, with a note;
//   a whole section that can never apply to its reader is irrelevance, which
//   the house rule (FX-7) says to hide. A single control with an unmet
//   precondition is still disabled with its reason.
//
//   AGENCY — what an agency's people change for their own agency: access
//   grants and roles, service accounts, SSH targets, alerts, the audit export,
//   and the recycle bin (a composer's). `requires` is the flat /capabilities permission the section needs
//   ("holds it somewhere"); `global` is the flag its install-wide parts ask
//   for, and each section explains those control by control.
//
// Sections are addressable: /settings?tab=<key>. An address the caller may not
// open falls back to their first section.
//
// (The agency catalog is on Scopes → Agencies, and Runners has its own view;
// neither is duplicated here.)
const SECTIONS = [
  { group: "Installation", key: "general", label: "General", requires: "configureAppGlobal", global: "configureAppGlobal" },
  // 2.5.9 FO-11 (question 269): the installation freeze is Manage freezes's on
  // every agency, a section of its own; a global administrator without it
  // reads it, read-only with the reason (`alsoFor`).
  { group: "Installation", key: "freezes", label: "Freezes", requires: "manageFreezesGlobal", alsoFor: "configureAppGlobal", global: "manageFreezesGlobal" },
  { group: "Installation", key: "notifications", label: "Notifications", requires: "configureAppGlobal", global: "configureAppGlobal" },
  { group: "Installation", key: "vault", label: "Installation secret store", requires: "configureAppGlobal", global: "configureAppGlobal" },
  { group: "Installation", key: "observability", label: "Observability", requires: "configureAppGlobal", global: "configureAppGlobal" },
  { group: "Installation", key: "logstorage", label: "Log Storage", requires: "configureAppGlobal", global: "configureAppGlobal" },
  { group: "Installation", key: "audit", label: "Audit & Compliance", requires: "configureAppGlobal", global: "configureAppGlobal" },
  // 2.5.1 SG1: the nightly backup and the keys it is encrypted to (optional).
  { group: "Installation", key: "backups", label: "Backups", requires: "configureAppGlobal", global: "configureAppGlobal" },
  // This server running shell jobs itself: its switch, its concurrency and the
  // agencies it serves (LR-1, LR-43).
  { group: "Installation", key: "localrunner", label: "Local runner", requires: "configureAppGlobal", global: "configureAppGlobal" },
  // 2.5.7 RK-10: refuse runners without memory-backed storage for every agency.
  { group: "Installation", key: "runnerstorageall", label: "Runner storage", requires: "configureAppGlobal", global: "configureAppGlobal" },
  { group: "Agency", key: "users", label: "Users & Access", requires: "manageRoles", global: "manageRolesGlobal" },
  // ET-C: minting one IS granting a role, so it sits behind manageRoles rather
  // than configureApp — the same permission that edits access grants.
  { group: "Agency", key: "serviceaccounts", label: "Service Accounts", requires: "manageRoles", global: "manageRolesGlobal" },
  // 2.4.0 R8 (question 47): every agency's repository, Global's included; an
  // agency's administrator sees their own. It replaces the Installation
  // group's GitLab Connection (Global's alone, through a deprecated route).
  { group: "Agency", key: "repositories", label: "Repositories", requires: "configureApp", global: "configureAppGlobal" },
  { group: "Agency", key: "targets", label: "SSH Targets", requires: "configureApp", global: "configureAppGlobal" },
  // 2.5.1 SG3: an agency's own Vault, its administrators' to connect; in
  // Global, a pointer to the Installation group's Vault.
  { group: "Agency", key: "agencyvault", label: "Secret store", requires: "configureApp", global: "configureAppGlobal" },
  // 2.5.8 SC6a: the agency's SSH certificate issuers, CAs and rotation.
  { group: "Agency", key: "sshcerts", label: "SSH certificates", requires: "configureApp", global: "configureAppGlobal" },
  // 2.5.0 C4 (AL-1 to AL-3): an agency's alert rules and push targets, its
  // administrators' to change. The relay they send through stays on
  // Notifications, in the Installation group.
  { group: "Agency", key: "alerts", label: "Alerts", requires: "configureApp", global: "configureAppGlobal" },
  // 2.5.7 RK-10: the agency's own "Refuse runners without memory-backed storage".
  { group: "Agency", key: "runnerstorage", label: "Runner storage", requires: "configureApp", global: "configureAppGlobal" },
  // 2.5.0 C7 (C1, CF-5): an agency's administrator exports their agencies'
  // audit rows. A global administrator has the whole trail in Audit &
  // Compliance, so this one is not listed for them (`unless`).
  { group: "Agency", key: "auditexport", label: "Audit Export", requires: "configureApp", global: "configureAppGlobal", unless: "configureAppGlobal" },
  // RH: cross-kind. Since 2.5.0 (C3, SO-2) anyone who composes somewhere lists,
  // restores and purges the deleted definitions of the agencies they compose
  // on; the server keeps the list to those.
  { group: "Agency", key: "recyclebin", label: "Recycle Bin", requires: "compose", global: "composeAdmin" },
] as const;

/** Agency sections that, in Central, only say "switch to an agency" (2.6.2). */
const CENTRAL_POINTERS = ["agencyvault", "sshcerts", "runnerstorage"];

type SectionKey = (typeof SECTIONS)[number]["key"];
type CapKey = (typeof SECTIONS)[number]["requires"] | "configureAppGlobal";
type GlobalKey = (typeof SECTIONS)[number]["global"];

export function Settings() {
  const [caps, setCaps] = useState<Capabilities | null>(null);
  const [params, setParams] = useSearchParams();
  const access = useMyAccess();

  useEffect(() => {
    fetchCapabilities().then(setCaps);
  }, []);

  // 2.6.2 — in Central, a section that can only point somewhere else is not
  // offered: an agency's own secret store, certificates and runner storage
  // (Central has none; the installation's are in the group above), SSH Targets
  // once Central holds no host record, and the Recycle Bin once it is empty.
  // The section the address names is always kept, so a link still lands.
  const inCentral = useInCentral();
  const holdsHosts = useCentralHolds(inCentral ? ["host"] : []);
  const binQ = useGet<{ items?: unknown[] }>(
    () => (inCentral ? api.GET("/recycle-bin") : Promise.resolve({ data: { items: [] } })) as never,
    [inCentral],
  );
  const deadInCentral = new Set<string>(inCentral ? CENTRAL_POINTERS : []);
  if (inCentral && holdsHosts.known && holdsHosts.held.length === 0) deadInCentral.add("targets");
  if (inCentral && !binQ.loading && !binQ.error && (binQ.data?.items ?? []).length === 0) deadInCentral.add("recyclebin");

  if (caps == null) {
    return <InlineLoading style={{ padding: 16 }} />;
  }

  const visible = SECTIONS.filter(
    (s) =>
      (caps[s.requires as CapKey] || ("alsoFor" in s && caps[s.alsoFor])) &&
      !("unless" in s && caps[s.unless]) &&
      (!deadInCentral.has(s.key) || s.key === params.get("tab")),
  );
  if (visible.length === 0) {
    return (
      <div style={{ padding: 24, color: c.textSec, fontSize: c.fontBody }}>
        You don't administer anything here. Settings are for an agency's administrators and for global administrators; open{" "}
        <strong>My access</strong> from your name in the sidebar to see what your groups grant you.
      </div>
    );
  }

  // The section the address names, when the caller may open it; else their first.
  const wanted = params.get("tab");
  const current = visible.find((s) => s.key === wanted) ?? visible[0];
  const section: SectionKey = current.key;
  const setSection = (key: SectionKey) => {
    const next = new URLSearchParams(params);
    next.set("tab", key);
    setParams(next, { replace: true });
  };
  // The active section's global flag — `undefined` (an older server) is false.
  const isGlobal = !!caps[current.global as GlobalKey];
  const chip = accessChip(access ?? null);

  return (
    <div>
      <TimezoneAlert />
      <div style={{ display: "grid", gridTemplateColumns: "210px 1fr", gap: 20, alignItems: "start" }}>
        <div>
          {/* Who the reader is here (LR-86): it decides which of the two groups
              below exist for them. */}
          {chip && (
            <div
              title="Your access. Open My access from your name in the sidebar for the detail."
              style={{ margin: "0 14px 10px", display: "inline-flex", padding: "2px 8px", borderRadius: c.radiusChip, border: `1px solid ${c.border}`, fontSize: c.fontXs, fontWeight: 600, color: c.textSec }}
            >
              {chip}
            </div>
          )}
          {visible.map((s, i) => {
            const isFirstInGroup = i === 0 || visible[i - 1].group !== s.group;
            const active = section === s.key;
            return (
              <div key={s.key}>
                {isFirstInGroup && (
                  <div
                    style={{
                      padding: i === 0 ? "4px 14px 6px" : "14px 14px 6px",
                      fontSize: c.fontXs,
                      fontFamily: c.sansCond,
                      fontWeight: 700,
                      color: c.textSec,
                      textTransform: "uppercase",
                      letterSpacing: 0.7,
                      opacity: 0.7,
                      marginTop: i === 0 ? 0 : 4,
                      borderTop: i === 0 ? "none" : `1px solid ${c.border}`,
                    }}
                  >
                    {s.group}
                  </div>
                )}
                <div
                  data-section={s.key}
                  onClick={() => setSection(s.key)}
                  style={{
                    padding: "9px 14px",
                    borderRadius: c.radiusChip,
                    fontSize: c.fontSm,
                    cursor: "pointer",
                    userSelect: "none",
                    background: active ? `${c.primary}1a` : "transparent",
                    color: active ? c.primary : c.textSec,
                    fontWeight: active ? 600 : 400,
                    marginBottom: 1,
                  }}
                >
                  {s.label}
                </div>
              </div>
            );
          })}
        </div>
        {/* minWidth 0 (2.5.2): a 1fr column grows to its content's minimum width,
            so SSH Targets' wide tables widened the whole page instead of
            scrolling inside their cards, and their edit rows sat off screen. */}
        <div style={{ minWidth: 0 }}>
          {section === "general" && (
            <>
              <GeneralSection canWrite={isGlobal} />
              {/* 2.5.9 (question 269): the freeze has a section of its own. */}
              <div style={{ marginTop: 16, fontSize: c.fontSm, color: c.textSec }}>
                The installation freeze is set, scheduled and lifted under{" "}
                <a href="?tab=freezes" style={{ color: c.primary }} onClick={(e) => { e.preventDefault(); setSection("freezes"); }}>Settings → Freezes</a>, by
                whoever holds Manage freezes on every agency.
              </div>
            </>
          )}
          {section === "freezes" && <InstallationFreezeCard canWrite={isGlobal} />}
          {section === "notifications" && <NotificationsSection canWrite={isGlobal} />}
          {section === "repositories" && <RepositoriesSection isGlobal={isGlobal} />}
          {section === "vault" && <VaultSection canWrite={isGlobal} />}
          {section === "observability" && <ObservabilitySection canWrite={isGlobal} />}
          {/* 2.5.3 CA-12: Central holds no host record; while it still holds
              some from before, they are listed for their way out. */}
          {section === "targets" && (
            <CentralGate holds={["host"]}>
              <SshTargetsSection canWrite={isGlobal} />
            </CentralGate>
          )}
          {section === "alerts" && <AlertsSection isGlobal={isGlobal} />}
          {section === "agencyvault" && <AgencyVaultSection isGlobal={isGlobal} />}
          {section === "sshcerts" && <SshCertificatesSection isGlobal={isGlobal} />}
          {section === "logstorage" && <LogStorageSection canWrite={isGlobal} />}
          {section === "users" && <UsersAccessSection />}
          {section === "serviceaccounts" && <ServiceAccountsSection canGrantEverywhere={isGlobal} />}
          {section === "audit" && <AuditComplianceSection canWrite={isGlobal} />}
          {section === "auditexport" && <AuditExportSection />}
          {section === "localrunner" && <LocalRunnerSection canWrite={isGlobal} />}
          {section === "backups" && <BackupsSection canWrite={isGlobal} />}
          {section === "recyclebin" && <RecycleBinSection />}
          {section === "runnerstorage" && <RunnerStorageSection isGlobal={isGlobal} />}
          {section === "runnerstorageall" && <InstallationRunnerStorageSection canWrite={isGlobal} />}
        </div>
      </div>
    </div>
  );
}
