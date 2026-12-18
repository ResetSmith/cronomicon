// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.0 (deferred item 4) — the summary beside the composer. On a page wide
// enough for the form and the rail, the rail states the job as the form
// holds it (the edit's groups and target, where its runs go) and the
// "Effective binding" recap is not drawn; on a narrow one, the form is as
// before. jsdom has no ResizeObserver or layout: both are stubbed here.

const SCOPES = [
  { id: "sc1", scope: "Prod", hosts: ["db-01", "web-01"], groups: [{ name: "web", hostCount: 1 }, { name: "db", hostCount: 1 }], agencies: ["FIN"] },
  // Lists no hosts and no groups: they are in a runner's own inventory.
  { id: "sc2", scope: "Local", hosts: [], groups: [], agencies: ["FIN"] },
];

const GLOBAL_JOB = {
  id: 8,
  name: "legacy-global",
  source: "cronomicon",
  scriptRef: "tools/backup.sh",
  scope: "Prod",
  targetGroups: ["db", "retired"],
  prompts: [],
  schedules: [],
  enabled: true,
};

const posts: { path: string; body: Record<string, unknown> }[] = [];

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { path?: { jobId?: number } } }) => {
        if (path === "/jobs/{jobId}") {
          return opts?.params?.path?.jobId === 8 ? { data: GLOBAL_JOB } : { data: undefined, error: {} };
        }
        if (path === "/scopes") return { data: SCOPES };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: [] } };
        if (path === "/scripts/{name}") {
          return { data: { name: "tools/backup.sh", runType: "bash", variables: [], prompts: [] } };
        }
        return { data: [] };
      }),
      POST: vi.fn(async (path: string, opts: { body: Record<string, unknown> }) => {
        posts.push({ path, body: opts.body });
        return { data: { id: 99 }, response: { ok: true, status: 200 } };
      }),
      PUT: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
      DELETE: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: true,
      // An unrestricted composer: until 2.5.3 it was offered "No scope".
      composeUnbound: true,
      manageRoles: false,
      configureApp: false,
      manageEnvVars: true,
    })),
  };
});

import { JobComposer } from "./JobComposer";

let width = 1400;
beforeEach(() => {
  posts.length = 0;
  class RO {
    cb: () => void;
    constructor(cb: () => void) {
      this.cb = cb;
    }
    observe() {
      this.cb();
    }
    disconnect() {}
  }
  vi.stubGlobal("ResizeObserver", RO);
  vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockImplementation(() => width);
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const renderComposer = (url: string) =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <JobComposer />
    </MemoryRouter>,
  );

describe("JobComposer's summary rail", () => {
  it("states the job beside the form on a wide page, and drops the recap", async () => {
    width = 1400;
    const { findByRole, queryByText } = renderComposer("/compose?id=8");
    const rail = await findByRole("complementary", { name: "Job summary" });
    await waitFor(() => expect(within(rail).getByText("2 groups")).toBeTruthy());
    expect(within(rail).getByText("db, retired")).toBeTruthy();
    expect(within(rail).getByText("Prod")).toBeTruthy();
    // Where its runs go comes once the script's run type is known.
    expect(await within(rail).findByText("Any runner that serves the scope")).toBeTruthy();
    expect(within(rail).getByText("This job")).toBeTruthy();
    expect(within(rail).getByText("Needs a look")).toBeTruthy();
    expect(queryByText("Effective binding")).toBeNull();
  });

  it("keeps today's form on a narrow page", async () => {
    width = 900;
    const { findByText, queryByRole } = renderComposer("/compose?id=8");
    expect(await findByText("Effective binding")).toBeTruthy();
    expect(queryByRole("complementary", { name: "Job summary" })).toBeNull();
  });
});
