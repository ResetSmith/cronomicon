// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

// 2.6.3 — every foldable section's id, by page. An id is the key of a choice
// kept in people's browsers: renaming one forgets it, and two sections that
// share an id fold together. This pins the list, so a rename is deliberate.
const FILES = [
  "views/Jobs.tsx",
  "components/Annotation.tsx",
  "views/scheduling/ReactionPanels.tsx",
  "views/Workflows.tsx",
  "views/Runners.tsx",
  "views/runners/CertGrants.tsx",
  "views/runners/RunnerKeys.tsx",
  "views/Scripts.tsx",
  "views/Schedules.tsx",
  "views/history/ExecutionsTab.tsx",
];

function idsIn(file: string): string[] {
  const src = readFileSync(resolve(__dirname, "..", file), "latin1");
  return [...src.matchAll(/collapseId=(?:"([^"]+)"|\{`([^`]+)`\})/g)].map((m) => m[1] ?? m[2]);
}

describe("foldable section ids (2.6.3)", () => {
  it("are the ones shipped, page by page", () => {
    const all = FILES.flatMap(idsIn);
    expect([...new Set(all)].sort()).toEqual(
      [
        "${kind}s.notes",
        "${kind}s.reactedOnBy",
        "${kind}s.reactsTo",
        "history.advanced",
        "history.log",
        "history.login",
        "history.received",
        "history.where",
        "jobs.analytics",
        "jobs.fileArrivals",
        "jobs.login",
        "jobs.receives",
        "jobs.runs",
        "jobs.schedules",
        "jobs.script",
        "jobs.tags",
        "jobs.when",
        "jobs.where",
        "runners.agency",
        "runners.capabilities",
        "runners.certificates",
        "runners.hostKeys",
        "runners.injection",
        "runners.registration",
        "runners.reliability",
        "runners.runs",
        "runners.running",
        "runners.scopes",
        "runners.settings",
        "runners.sshKeys",
        "runners.tags",
        "schedules.tags",
        "schedules.usedBy",
        "schedules.values",
        "scripts.lint",
        "scripts.receives",
        "scripts.source",
        "scripts.tags",
        "scripts.usedBy",
        "workflows.calendars",
        "workflows.runs",
        "workflows.steps",
        "workflows.tags",
      ].sort(),
    );
  });

  it("follow <page>.<section>", () => {
    for (const id of FILES.flatMap(idsIn)) expect(id).toMatch(/^(\$\{kind\}s|[a-z]+)\.[a-zA-Z]+$/);
  });
});
