// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

// 2.7.0 — every foldable section's id, by page. An id is the key of a choice
// kept in people's browsers: renaming one forgets it, and two sections that
// share an id fold together. This pins the list, so a rename is deliberate.
const FILES = [
  "views/Jobs.tsx",
  "views/scheduling/ReactionPanels.tsx",
  "views/Workflows.tsx",
  "views/Runners.tsx",
  "views/runners/CertGrants.tsx",
  "views/runners/RunnerKeys.tsx",
  "views/Scripts.tsx",
  "views/Schedules.tsx",
  "components/panelParts.tsx",
  "views/scopes/ScopesTab.tsx",
  "views/scopes/AgenciesTab.tsx",
  "views/envvars/VariablesTab.tsx",
  "views/envvars/SecretsTab.tsx",
  "views/envvars/SshKeysTab.tsx",
  "views/envvars/KeyRunners.tsx",
  "views/envvars/RowUsage.tsx",
  "views/envvars/ui.tsx",
  "views/history/GitSyncTab.tsx",
  "views/workflows/WorkflowRunDetail.tsx",
  "views/history/ExecutionsTab.tsx",
  "views/JobComposer.tsx",
  "views/WorkflowEditor.tsx",
];

function idsIn(file: string): string[] {
  const src = readFileSync(resolve(__dirname, "..", file), "latin1");
  return [...src.matchAll(/collapseId=(?:"([^"]+)"|\{`([^`]+)`\})/g)].map((m) => m[1] ?? m[2]);
}

describe("foldable section ids (2.7.0)", () => {
  it("are the ones shipped, page by page", () => {
    const all = FILES.flatMap(idsIn);
    expect([...new Set(all)].sort()).toEqual(
      [
        "${kind}s.reactedOnBy",
        "${kind}s.reactsTo",
        "${kind}s.usage",
        "${page}.reference",
        "agencies.concurrency",
        "agencies.elsewhere",
        "agencies.groups",
        "agencies.members",
        "agencies.vaultPaths",
        "compose.login",
        "compose.receives",
        "compose.what",
        "compose.when",
        "compose.where",
        "gitsync.files",
        "gitsync.message",
        "history.advanced",
        "history.log",
        "history.login",
        "history.received",
        "history.where",
        "jobs.analytics",
        "jobs.fileArrivals",
        "jobs.login",
        "jobs.managed",
        "jobs.receives",
        "jobs.runs",
        "jobs.schedules",
        "jobs.script",
        "jobs.tags",
        "jobs.when",
        "jobs.where",
        "keys.details",
        "keys.publicKey",
        "keys.runners",
        "keys.tags",
        "runners.agency",
        "runners.capabilities",
        "runners.certificates",
        "runners.injection",
        "runners.registration",
        "runners.running",
        "runners.runs",
        "runners.scopes",
        "runners.settings",
        "runners.sshKeys",
        "runners.tags",
        "schedules.managed",
        "schedules.tags",
        "schedules.usedBy",
        "schedules.values",
        "scopes.inventory",
        "scopes.placement",
        "scopes.ssh",
        "scopes.tags",
        "scripts.lint",
        "scripts.receives",
        "scripts.source",
        "scripts.tags",
        "scripts.usedBy",
        "scripts.variables",
        "secrets.details",
        "secrets.tags",
        "secrets.value",
        "variables.details",
        "variables.tags",
        "variables.value",
        "workfloweditor.steps",
        "workfloweditor.what",
        "workfloweditor.when",
        "workflowgraph.what",
        "workflowgraph.when",
        "workflowrun.graph",
        "workflowrun.timeline",
        "workflows.calendars",
        "workflows.managed",
        "workflows.runs",
        "workflows.steps",
        "workflows.tags",
      ].sort(),
    );
  });

  it("follow <page>.<section>", () => {
    for (const id of FILES.flatMap(idsIn)) expect(id).toMatch(/^(\$\{kind\}s|\$\{page\}|[a-z]+)\.[a-zA-Z]+$/);
  });

  // Folds that are not a Section (a Disclosure with useSectionOpen) name
  // their id in a call the pattern above cannot see (2.7.0 deferred items).
  it("pins the folds kept through useSectionOpen", () => {
    const src = (f: string) => readFileSync(resolve(__dirname, "..", f), "latin1");
    expect(src("views/Runners.tsx")).toContain(`useSectionOpen("runners.registrationTokens"`);
    expect(src("views/settings/SshCertificates.tsx")).toContain(`useSectionOpen("settings.sshCertFiles"`);
  });
});
