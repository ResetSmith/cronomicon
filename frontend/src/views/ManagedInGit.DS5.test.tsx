// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.6.0 DS5 (DS-2, question 277): a definition is Git-owned or app-owned, and a
// Git-owned one is read-only in the app. Every screen that meets one says so in
// one sentence (`ManagedInGit`), with the file and whose repository it is in,
// and none of them names a publish flow (gone with 2.6.0). Pinned here:
//   · the sentence: the file, a bare directory read as no file, an agency it
//     cannot name, the built-in agency by its current name, the editor's line;
//   · the workflow editor and the schedule builder on a Git-owned definition:
//     the notice instead of the form, for a reader without Compose too;
//   · the schedule builder on a link to a Git schedule: the in-app read finds
//     none (one name is one schedule per agency), so it asks for the Git one
//     and shows the notice rather than "could not load".

let caps: Record<string, boolean> = { compose: true };
let WF: Record<string, unknown> = {};
let SCHED_APP: unknown = null;
let SCHED_GIT: unknown = null;
let JOB: unknown = null;
// The agency context (production's nameOf answers a known agency's name and
// the bare id for any other); null outside it, as the editors' tests run.
const { CTX } = vi.hoisted(() => ({ CTX: { current: null as null | { nameOf: (id: string) => string } } }));
const scheduleReads: Record<string, unknown>[] = [];

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    fetchCapabilities: vi.fn(async () => ({ compose: false, composeUnbound: false, ...caps })),
    api: {
      GET: vi.fn(async (path: string, init?: { params?: { query?: Record<string, unknown> } }) => {
        if (path === "/workflows/{workflowId}") return { data: WF };
        if (path === "/jobs/{jobId}") return { data: JOB };
        if (path === "/schedule-defs/{name}") {
          const q = init?.params?.query ?? {};
          scheduleReads.push(q);
          const row = q.source === "git" ? SCHED_GIT : SCHED_APP;
          return row ? { data: row } : { error: { message: "not found" }, data: undefined };
        }
        if (path === "/jobs" || path === "/workflows") return { data: { items: [], totalItems: 0 } };
        if (path === "/calendars") return { data: { items: [] } };
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
      PUT: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
      DELETE: vi.fn(async () => ({ data: {}, response: { ok: true, status: 200 } })),
    } as unknown as typeof actual.api,
  };
});
vi.mock("../agency", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../agency")>();
  return { ...actual, useAgencyOptional: () => CTX.current };
});
vi.mock("../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/access")>();
  return { ...actual, useMyAccess: () => null, fetchMyAccess: vi.fn(async () => null) };
});

import { ManagedInGit, definitionFile } from "../components/ManagedInGit";
import { setGlobalAgencyName } from "../globalName";
import { WorkflowEditor } from "./WorkflowEditor";
import { ScheduleBuilder } from "./ScheduleBuilder";
import { JobComposer } from "./JobComposer";
import { ReactionsEditor } from "./scheduling/ReactionsEditor";

globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
} as unknown as typeof ResizeObserver;

beforeEach(() => {
  caps = { compose: true };
  WF = {};
  SCHED_APP = null;
  SCHED_GIT = null;
  scheduleReads.length = 0;
  JOB = null;
  CTX.current = null;
  setGlobalAgencyName("Administration");
});
afterEach(cleanup);

const note = () => screen.getByRole("note").textContent ?? "";

describe("ManagedInGit — the one sentence", () => {
  it("names the file and says the next sync brings the change in", () => {
    render(<ManagedInGit kind="job" sourcePath="jobs/db/backup.yaml" agencyId="ag-ops" />);
    expect(screen.getByText("jobs/db/backup.yaml").tagName).toBe("CODE");
    // Outside the agency context the agency cannot be named, and an id is
    // never shown in its place.
    expect(note()).toBe(
      "This job is managed in Git: read-only here. Change jobs/db/backup.yaml in its agency's repository; the next sync brings the change in.",
    );
    expect(note()).not.toMatch(/publish|ag-ops/i);
  });

  it("reads a bare directory, or no path, as no file", () => {
    expect(definitionFile("jobs/")).toBeNull();
    expect(definitionFile(null)).toBeNull();
    expect(definitionFile("  /workflows/a.yaml ")).toBe("workflows/a.yaml");
    render(<ManagedInGit kind="workflow" sourcePath="workflows/" />);
    expect(note()).toMatch(/Change its file in its agency's repository/);
  });

  it("names the agency by its name in the agency context, and never by its id", () => {
    CTX.current = { nameOf: (id) => (id === "ag-ops" ? "Operations" : id) };
    render(<ManagedInGit kind="job" sourcePath="jobs/a.yaml" agencyId="ag-ops" />);
    expect(note()).toMatch(/Change jobs\/a\.yaml in Operations's repository;/);
    cleanup();
    // An agency the context does not know: nameOf answers the id itself.
    render(<ManagedInGit kind="job" sourcePath="jobs/a.yaml" agencyId="ag-9f1c" />);
    expect(note()).toMatch(/in its agency's repository;/);
    expect(note()).not.toMatch(/ag-9f1c/);
  });

  it("tells the built-in agency's leftover that its repository does not sync, never \"the next sync\"", () => {
    // (Review of DS5, finding 1.) The registry never syncs the built-in
    // agency (2.5.3 CA-2): a Git row it holds is a leftover.
    render(<ManagedInGit kind="job" sourcePath="jobs/old.yaml" agencyId="global" />);
    expect(note()).toBe(
      "This job is managed in Git: read-only here. It is jobs/old.yaml of Administration's leftover repository, which no " +
        "longer syncs: Administration runs nothing. To keep it, the agency whose work it is adds the file to its own " +
        "repository (Download files gives it with what it needs).",
    );
    cleanup();
    // A schedule has Download files too since 2.6.1 (HO-7): its one file.
    render(<ManagedInGit kind="schedule" sourcePath="schedules/old.yaml" agencyId="global" />);
    expect(note()).not.toMatch(/next sync/);
    expect(note()).toMatch(/adds the file to its own repository \(Download files gives it\)\.$/);
  });

  it("says, in an editor, that only a definition built in the app is edited there (or copied, for a clone)", () => {
    render(<ManagedInGit kind="schedule" sourcePath="schedules/nightly.yaml" editor />);
    expect(note()).toMatch(/Only a schedule built in the app is edited here\.$/);
    cleanup();
    render(<ManagedInGit kind="job" sourcePath="jobs/a.yaml" editor="copied" />);
    expect(note()).toMatch(/Only a job built in the app is copied here\.$/);
  });
});

describe("the editors on a Git-owned definition", () => {
  const renderAt = (url: string, el: JSX.Element) => render(<MemoryRouter initialEntries={[url]}>{el}</MemoryRouter>);

  it("the workflow editor shows the notice with the file, and no form", async () => {
    WF = { id: 3, name: "deploy", source: "git", sourcePath: "workflows/team/deploy.yaml", ownerAgency: "ag-ops", steps: [] };
    renderAt("/workflow-editor?id=3", <WorkflowEditor />);
    await waitFor(() => expect(screen.getByText("workflows/team/deploy.yaml")).toBeTruthy());
    expect(note()).toMatch(/This workflow is managed in Git: read-only here\./);
    expect(note()).toMatch(/Only a workflow built in the app is edited here\./);
    expect(screen.queryByRole("button", { name: /save/i })).toBeNull();
  });

  it("the workflow editor shows it to a reader without Compose too", async () => {
    caps = { compose: false };
    WF = { id: 3, name: "deploy", source: "git", sourcePath: "workflows/team/deploy.yaml", ownerAgency: "ag-ops", steps: [] };
    renderAt("/workflow-editor?id=3", <WorkflowEditor />);
    await waitFor(() => expect(screen.getByText("workflows/team/deploy.yaml")).toBeTruthy());
    expect(screen.queryByText(/requires the/)).toBeNull();
  });

  it("the schedule builder asks for the Git schedule when no in-app one answers, and shows the notice", async () => {
    SCHED_GIT = { name: "nightly", source: "git", cron: "0 2 * * *", sourcePath: "schedules/nightly.yaml", ownerAgency: "ag-ops" };
    renderAt("/schedule-builder?name=nightly&agencyId=ag-ops", <ScheduleBuilder />);
    await waitFor(() => expect(screen.getByText("schedules/nightly.yaml")).toBeTruthy());
    expect(note()).toMatch(/This schedule is managed in Git: read-only here\./);
    expect(scheduleReads).toEqual([
      { source: "cronomicon", agencyId: "ag-ops" },
      { source: "git", agencyId: "ag-ops" },
    ]);
    expect(screen.queryByText(/Could not load/)).toBeNull();
    expect(screen.queryByRole("button", { name: /save/i })).toBeNull();
  });

  it("the schedule builder shows the notice to a reader without Compose, not the refusal", async () => {
    caps = { compose: false };
    SCHED_GIT = { name: "nightly", source: "git", cron: "0 2 * * *", sourcePath: "schedules/nightly.yaml", ownerAgency: "ag-ops" };
    renderAt("/schedule-builder?name=nightly&agencyId=ag-ops", <ScheduleBuilder />);
    await waitFor(() => expect(screen.getByText("schedules/nightly.yaml")).toBeTruthy());
    expect(screen.queryByText(/requires the/)).toBeNull();
  });

  it("the job composer shows the notice to a reader without Compose, not the refusal", async () => {
    caps = { compose: false };
    JOB = { id: 5, name: "backup", source: "git", sourcePath: "jobs/backup.yaml", ownerAgency: "ag-ops", type: "bash" };
    renderAt("/compose?id=5", <JobComposer />);
    await waitFor(() => expect(screen.getByText("jobs/backup.yaml")).toBeTruthy());
    expect(note()).toMatch(/Only a job built in the app is edited here\.$/);
    expect(screen.queryByText(/requires the/)).toBeNull();
  });

  it("the job composer says a Git job is not copied, on a clone", async () => {
    JOB = { id: 5, name: "backup", source: "git", sourcePath: "jobs/backup.yaml", ownerAgency: "ag-ops", type: "bash" };
    renderAt("/compose?cloneFrom=5", <JobComposer />);
    await waitFor(() => expect(screen.getByText("jobs/backup.yaml")).toBeTruthy());
    expect(note()).toMatch(/Only a job built in the app is copied here\.$/);
  });

  it("the reactions editor's Git arm says the reactions are the file's", () => {
    render(<ReactionsEditor value={[]} onChange={() => {}} ownerKind="workflow" ownerName="deploy" ownerSource="git" />);
    expect(note()).toMatch(/^This workflow is managed in Git: read-only here\./);
    expect(note()).toMatch(/So are its reactions: they are the spec\.reactions list in its file\.$/);
  });

  it("the schedule builder still says it could not load a schedule neither source holds", async () => {
    renderAt("/schedule-builder?name=gone", <ScheduleBuilder />);
    await waitFor(() => expect(screen.getByText('Could not load schedule "gone".')).toBeTruthy());
    expect(screen.queryByRole("note")).toBeNull();
  });

  it("the schedule builder edits an in-app schedule as before, asking once", async () => {
    SCHED_APP = { name: "nightly", source: "cronomicon", cron: "0 2 * * *", ownerAgency: "ag-ops" };
    renderAt("/schedule-builder?name=nightly&agencyId=ag-ops", <ScheduleBuilder />);
    await waitFor(() => expect(screen.getByDisplayValue("0 2 * * *")).toBeTruthy());
    expect(scheduleReads).toHaveLength(1);
  });
});
