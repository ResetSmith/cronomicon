// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// A secret's Usage (2.5.1 SG2.4): references, runs that used it, and changes,
// with a mark on an actor outside the agency or a global administrator.

const USAGE = {
  kind: "secret",
  id: "s1",
  name: "FIN_TOKEN",
  owner: "ag:FIN",
  references: [
    { via: "binding", ownerKind: "job", ownerId: "job-fin", name: "fin-deploy", scope: "fin-hosts" },
    { via: "become", ownerKind: "job", ownerId: "job-play", name: "fin-play", scope: "fin-hosts" },
  ],
  uses: { days7: 1, days30: 4, days90: 9 },
  recent: [{ at: "2026-10-21T08:00:00Z", traceId: "run-1", via: "binding", jobName: "fin-deploy", runnerName: "fin-runner" }],
  changes: [
    { at: "2026-10-21T09:00:00Z", actor: "root@corp", action: "revealed", actorRelation: "global_admin" },
    { at: "2026-10-20T09:00:00Z", actor: "ana@corp", action: "created", actorRelation: "member" },
  ],
};
// A key's Usage, two of whose records belong to agencies the reader does not
// read: counted, never named (2.5.1 review A3).
const KEY_USAGE = {
  ...USAGE,
  kind: "key",
  id: "k1",
  name: "fin-deploy-key",
  otherAgencyRecords: 2,
  // 2.5.7 RK-8: a connection test's use, which is not a run.
  recent: [
    ...USAGE.recent,
    { at: "2026-10-22T08:00:00Z", traceId: "test:t1", via: "test", runnerName: "fin-agent", runnerId: "rn-1",
      testedBy: "ana@corp", testResult: "auth_refused", scope: "fin-hosts" },
  ],
};
const paths: string[] = [];
const HELD = [
  { kind: "secret", id: "s-old", name: "OLD_SHARED", scope: "fin-hosts" },
  { kind: "key", id: "k-old", name: "old-deploy" },
];

vi.mock("../../agency", () => ({
  useAgencyOptional: () => ({ agency: "ag:FIN", agencyName: "Finance", onOverview: false }),
}));

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        paths.push(path);
        if (path === "/agencies/{agencyId}/held-by-global") return { data: { items: HELD } };
        if (path === "/ssh/credentials/{credentialId}/usage") return { data: KEY_USAGE };
        return { data: BIG ?? USAGE };
      }),
    } as unknown as typeof actual.api,
  };
});

import { HeldByGlobal, RowUsagePanel } from "./RowUsage";

// 2.6.2: a usage answer with long lists, when a test sets one.
let BIG: unknown = null;
afterEach(() => {
  cleanup();
  BIG = null;
});

// 2.6.2: the lists grow with the installation; each is read 25 at a time.
describe("RowUsagePanel — long lists (2.6.2)", () => {
  const refs = (n: number) => Array.from({ length: n }, (_, i) => ({ via: "host", ownerKind: "host", ownerId: `h${i}`, name: `node-${String(i).padStart(3, "0")}` }));
  const changes = (n: number) => Array.from({ length: n }, (_, i) => ({ at: `2026-10-21T09:00:${String(i % 60).padStart(2, "0")}Z`, actor: `user${i}@corp`, action: "updated", actorRelation: "member" }));
  const open = () =>
    render(
      <MemoryRouter>
        <RowUsagePanel kind="secret" id="s1" />
      </MemoryRouter>,
    );

  it("shows 25 references at a time and pages to the rest", async () => {
    BIG = { ...USAGE, references: refs(60), changes: [] };
    open();
    expect(await screen.findByText("node-000")).toBeTruthy();
    expect(screen.getByText("node-024")).toBeTruthy();
    expect(screen.queryByText("node-025")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Next/ }));
    expect(screen.getByText("node-025")).toBeTruthy();
    expect(screen.queryByText("node-000")).toBeNull();
  });

  it("pages the changes and says they are the latest 100 when the server sent its limit", async () => {
    BIG = { ...USAGE, references: [], changes: changes(100) };
    open();
    expect(await screen.findByText(/user0@corp/)).toBeTruthy();
    expect(screen.queryByText(/user25@corp/)).toBeNull();
    expect(screen.getByRole("note").textContent).toMatch(/latest 100 changes\. Older ones are in History → Change Log/);
  });

  it("shows no pager and no note for short lists", async () => {
    open();
    await screen.findByText("fin-play");
    expect(screen.queryByRole("button", { name: /Next/ })).toBeNull();
    expect(screen.queryByRole("note")).toBeNull();
  });
});

describe("RowUsagePanel", () => {
  it("shows the references, the runs and the changes, and marks a global administrator", async () => {
    render(
      <MemoryRouter>
        <RowUsagePanel kind="secret" id="s1" />
      </MemoryRouter>,
    );
    expect(await screen.findByText("fin-deploy", { selector: "a[href^='/runs?jobUid=']" })).toBeTruthy();
    expect(screen.getByText(/become password/)).toBeTruthy();
    expect(screen.getByText(/1 in 7 days · 4 in 30 · 9 in 90/)).toBeTruthy();
    expect(screen.getByText(/on fin-runner/)).toBeTruthy();
    expect(screen.getByText("Global administrator")).toBeTruthy();
    // The member's own change carries no mark.
    expect(screen.getAllByText(/Global administrator|Outside the agency/)).toHaveLength(1);
    expect(paths).toContain("/env-secrets/{secretId}/usage");
  });

  it("shows a connection test as a test, not a run", async () => {
    render(
      <MemoryRouter>
        <RowUsagePanel kind="key" id="k1" />
      </MemoryRouter>,
    );
    expect(await screen.findByText(/Connection test by ana@corp on/)).toBeTruthy();
    expect(screen.getByText("fin-agent", { selector: "a[href='/runners']" })).toBeTruthy();
    expect(screen.getByText(/auth refused/)).toBeTruthy();
    // The two references name their scope, and so does the test's use.
    expect(screen.getAllByText(/scope fin-hosts/)).toHaveLength(3);
    expect(document.querySelector("a[href*='test%3At1']")).toBeNull();
  });

  it("reads a key's usage from the key's route", async () => {
    paths.length = 0;
    render(
      <MemoryRouter>
        <RowUsagePanel kind="key" id="k1" />
      </MemoryRouter>,
    );
    await screen.findAllByText("fin-deploy");
    expect(paths).toContain("/ssh/credentials/{credentialId}/usage");
    expect(screen.getByText("2 host records of other agencies, not named here.")).toBeTruthy();
  });

  it("does not say nothing refers to a key that only other agencies' records name", async () => {
    render(
      <MemoryRouter>
        <RowUsagePanel kind="key" id="k1" />
      </MemoryRouter>,
    );
    expect(await screen.findByText(/of other agencies, not named here/)).toBeTruthy();
    expect(screen.queryByText("Nothing refers to it.")).toBeNull();
  });
});

describe("HeldByGlobal", () => {
  it("lists the agency's former secrets Global holds, of the tab's kind only, and opens one's usage", async () => {
    render(
      <MemoryRouter>
        <HeldByGlobal kind="secret" />
      </MemoryRouter>,
    );
    expect(await screen.findByText("Held by Global")).toBeTruthy();
    expect(screen.getByText(/Global holds them, and Global runs\s+nothing, so no run uses them: your agency's runs do not/)).toBeTruthy();
    expect(screen.queryByText("old-deploy")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /OLD_SHARED/ }));
    expect(await screen.findByLabelText("Usage")).toBeTruthy();
  });
});
