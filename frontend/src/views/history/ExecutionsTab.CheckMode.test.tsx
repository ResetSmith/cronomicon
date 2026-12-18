// @vitest-environment jsdom
// RP — check-mode visibility in History. A --check run records success/failure
// like any other run, so before this surface a dry run was indistinguishable
// from the deployment it rehearsed: the badge on the row and the callout in the
// expanded detail are the ONLY post-run record outside the log itself.
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";

// One run list + one detail, both configurable per test.
let listRuns: unknown[] = [];
let runDetail: unknown = undefined;

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/runs")
          return { data: { items: listRuns, page: 1, pageSize: 25, totalItems: listRuns.length, totalPages: 1 } };
        if (path === "/runs/{traceId}") return { data: runDetail };
        // The log endpoint is parseAs:"text" — data is a plain string.
        if (path === "/runs/{traceId}/log") return { data: "" };
        if (path === "/run-references/{traceId}") return { data: { references: [] } };
        return { data: {} };
      }),
      POST: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});

import { ExecutionsTab } from "./ExecutionsTab";

afterEach(() => {
  cleanup();
  listRuns = [];
  runDetail = undefined;
});

const checkRun = {
  traceId: "0198aaaa-bbbb-cccc-dddd-eeeeffff0001",
  jobName: "site-playbook",
  type: "ansible",
  executor: "runner",
  status: "success",
  manual: true,
  triggeredBy: "ops@example.com",
  startedAt: "2026-07-31T10:00:00Z",
  completedAt: "2026-07-31T10:01:00Z",
  durationMs: 60000,
  overrides: { ansibleCheck: true, ansibleTags: ["certs"] },
};

const renderTab = () => {
  const { container } = render(
    <MemoryRouter>
      <ExecutionsTab />
    </MemoryRouter>,
  );
  return within(container);
};

describe("History — check-mode visibility", () => {
  it("badges a check run on the row, without expanding it", async () => {
    listRuns = [checkRun];
    const q = renderTab();

    const badge = await q.findByText("Check");
    expect(badge.getAttribute("title")).toMatch(/applied nothing/);
  });

  it("does not badge an ordinary run", async () => {
    listRuns = [{ ...checkRun, overrides: { env: { FOO: "bar" } } }];
    const q = renderTab();

    await q.findByText("site-playbook");
    expect(q.queryByText("Check")).toBeNull();
  });

  it("states the dry-run reinterpretation in the expanded detail", async () => {
    listRuns = [checkRun];
    runDetail = checkRun;
    const q = renderTab();

    fireEvent.click(await q.findByText("site-playbook"));

    await waitFor(() => expect(q.getByText(/Check mode \(dry run\)/)).toBeTruthy());
    expect(q.getByText(/applied nothing/)).toBeTruthy();
    // The rest of the option set renders as the argv it produced.
    expect(q.getByText("--tags certs")).toBeTruthy();
  });

  it("renders the previously-invisible groups and raw --limit override keys", async () => {
    const run = {
      ...checkRun,
      overrides: { groups: ["webservers"], ansibleLimit: "web*:!quarantine" },
    };
    listRuns = [run];
    runDetail = run;
    const q = renderTab();

    fireEvent.click(await q.findByText("site-playbook"));

    await waitFor(() => expect(q.getByText("webservers")).toBeTruthy());
    expect(q.getByText("web*:!quarantine")).toBeTruthy();
  });

  // 2.7.0 — the block is in the Run dialog's sections, in the past tense; a
  // heading with nothing under it is not drawn.
  it("files each recorded change under the heading the Run dialog uses", async () => {
    const run = {
      ...checkRun,
      targetGroups: ["db"],
      overrides: {
        ansibleCheck: true,
        ansibleTags: ["certs"],
        env: { REGION: "us-2" },
        hosts: ["web-1"],
        sshUser: "deploy",
        sshCredential: "login_key",
      },
      // 2.7.0: what the run was given, merged (the detail's `env`).
      env: { REGION: "us-2", MODE: "safe", CRONOMICON_REACTED_TO_NAME: "build" },
    };
    listRuns = [run];
    runDetail = run;
    const q = renderTab();
    fireEvent.click(await q.findByText("site-playbook"));

    await waitFor(() => expect(q.getByText("What the script received")).toBeTruthy());
    const heads = ["What the script received", "Where it ran", "How it logged in", "Advanced"];
    for (const h of heads) expect(q.getByText(h)).toBeTruthy();
    const given = within(q.getByRole("list", { name: "Values the run was given" }));
    expect(q.getByText("Values it was given (3)")).toBeTruthy();
    const tagOf = (name: string) => given.getByText(name).closest("li")!.textContent;
    expect(tagOf("REGION")).toMatch(/us-2.*for this run/);
    expect(tagOf("MODE")).toMatch(/safe.*from the job$/);
    expect(tagOf("CRONOMICON_REACTED_TO_NAME")).toMatch(/set by Cronomicon/);
    expect(q.queryByText(/not recorded on a run/)).toBeNull();
    expect(q.getByText(/Target groups, the job's own/)).toBeTruthy();
    expect(q.getByText(/Hosts, chosen for this run/)).toBeTruthy();
    expect(q.getByText("login_key")).toBeTruthy();
    expect(q.getByText("--tags certs")).toBeTruthy();
    expect(q.queryByText(/Ad-hoc overrides/)).toBeNull();
  });

  it("says a scheduled run's values came from the job or its schedule, and does not guess which", async () => {
    const run = { ...checkRun, overrides: null, scheduleName: "nightly", env: { MODE: "fast" } };
    listRuns = [run];
    runDetail = run;
    const q = renderTab();
    fireEvent.click(await q.findByText("site-playbook"));

    const given = within(await waitFor(() => q.getByRole("list", { name: "Values the run was given" })));
    expect(given.getByText("MODE").closest("li")!.textContent).toMatch(/fast.*from the job or its schedule/);
  });

  it("says beside the log's heading that a running run's log is being followed", async () => {
    const run = { ...checkRun, status: "running", overrides: null };
    listRuns = [run];
    runDetail = run;
    const q = renderTab();
    fireEvent.click(await q.findByText("site-playbook"));
    await waitFor(() => expect(q.getByText("Log output (redacted)")).toBeTruthy());
    expect(q.getByText("Tailing")).toBeTruthy();
  });

  it("draws no heading a run has nothing under", async () => {
    const run = { ...checkRun, overrides: { hosts: ["web-1"] } };
    listRuns = [run];
    runDetail = run;
    const q = renderTab();
    fireEvent.click(await q.findByText("site-playbook"));

    await waitFor(() => expect(q.getByText("Where it ran")).toBeTruthy());
    expect(q.queryByText("What the script received")).toBeNull();
    expect(q.queryByText("How it logged in")).toBeNull();
    expect(q.queryByText("Advanced")).toBeNull();
  });
});
