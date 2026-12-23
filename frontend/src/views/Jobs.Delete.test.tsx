// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// The expanded-row Delete action. What is worth pinning is the GATE (an operator
// must never be offered a delete the server will refuse) and the two outcomes:
// the DELETE goes to the right id, and the 409 the server uses to protect
// git-synced rows is translated into a sentence rather than a status code.

// `compose` is the capability under test. A test that asserts the ABSENCE of
// Delete or + Create first waits for the capability fetch to have landed
// (capsLanded, below). Until 2.6.0 the "+ Publish to the repository" link, set
// in the same .then() as compose, was that positive control; the link went
// with Publish.
let composeOn = true;
// GC (v2.2.2) — revision history is a compose ADMINISTRATOR's (see the last block).
let composeAdminOn = false;
// What DELETE /jobs/{jobId} answers with. 409 is the server's git-source guard.
let deleteStatus = 200;
const deletes: { path: string; jobId: unknown }[] = [];

const GIT_JOB = { id: 2, name: "git-job", type: "bash", scope: "Prod", source: "git", status: "success" };
const GIT_JOB_ROW = { ...GIT_JOB, sourcePath: "jobs/git-job.yaml" };
const JOBS = {
  items: [
    { id: 1, name: "cronomicon-job", type: "bash", scope: "Prod", source: "cronomicon", status: "success" },
    GIT_JOB_ROW,
  ],
  totalItems: 2,
  totalPages: 1,
  page: 1,
  pageSize: 50,
};

// The list fetch resolves a macrotask late while fetchCapabilities resolves on a
// microtask. That ordering is what makes the negative tests sound: by the time a
// row is on screen, canCompose has already been applied.
const laterTick = () => new Promise((resolve) => setTimeout(resolve, 0));

// The agency in use and the person's access (2.5.0 C11): none unless a test
// sets them, which keeps every older test as it was.
const { inUse, myAccess } = vi.hoisted(() => ({
  inUse: { current: null as null | { agency: string; agencyName: string; nameOf?: (id: string) => string } },
  myAccess: { current: null as unknown },
}));
vi.mock("../agency", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../agency")>();
  return { ...actual, useAgencyOptional: () => inUse.current };
});
vi.mock("../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/access")>();
  return { ...actual, useMyAccess: () => myAccess.current };
});

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, opts?: { params?: { path?: { jobId?: number } } }) => {
        if (path === "/jobs") {
          await laterTick();
          return { data: JOBS };
        }
        // JobDetail's own re-fetch: undefined ⇒ it falls back to the list row.
        // The Git job's detail is the server's shape (DS5): the list row has
        // no ownerAgency, the detail has it and the file.
        if (path === "/jobs/{jobId}")
          return { data: opts?.params?.path?.jobId === 2 ? { ...GIT_JOB, sourcePath: "jobs/git-job.yaml", ownerAgency: "ag-ops" } : undefined };
        if (path === "/runs") return { data: { items: [] } };
        if (path === "/job-reference-bindings/{jobId}") return { data: { bindings: [] } };
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async (path: string, opts: { params?: { path?: { jobId?: number } } }) => {
        deletes.push({ path, jobId: opts?.params?.path?.jobId });
        return deleteStatus === 200
          ? { data: {}, response: { ok: true, status: 200 } }
          : { error: { message: "job is git-managed" }, response: { ok: false, status: deleteStatus } };
      }),
    } as unknown as typeof actual.api,
    fetchCapabilities: vi.fn(async () => ({
      vault: false,
      apprise: false,
      compose: composeOn,
      composeAdmin: composeAdminOn,
      manageRoles: false,
      configureApp: false,
      manageEnvVars: false,
      triggerJobs: true,
    })),
  };
});

import { Jobs } from "./Jobs";
import { fetchCapabilities } from "../api/client";

// capsLanded waits until the capability fetch has resolved and the component's
// .then() has run, so that what a test finds absent is absent because the
// capability is off and not because it is unread.
const capsLanded = async () => {
  const calls = vi.mocked(fetchCapabilities).mock.results;
  await waitFor(() => expect(calls.length).toBeGreaterThan(0));
  await calls[calls.length - 1].value;
  await act(async () => {});
};

beforeEach(() => {
  composeOn = true;
  composeAdminOn = false;
  deleteStatus = 200;
  deletes.length = 0;
});
afterEach(() => {
  cleanup();
  inUse.current = null;
  myAccess.current = null;
});

// Queries are scoped to this render's container rather than document.body, which
// keeps a second render in the same file from colliding.
const renderJobs = async () => {
  const { container } = render(
    <MemoryRouter>
      <Jobs />
    </MemoryRouter>,
  );
  const q = within(container);
  // Type into the search box to leave browse mode: the flat results table is the
  // same renderJobRow, minus the folder tree that has nothing to do with delete.
  fireEvent.change(q.getByPlaceholderText("Search jobs…"), { target: { value: "job" } });
  await waitFor(() => expect(q.getByText("cronomicon-job")).toBeTruthy());
  return q;
};

const expandRow = (q: ReturnType<typeof within>, name: string) => {
  const row = q.getByText(name).closest("tr");
  fireEvent.click(row!);
};

const deleteBtn = (q: ReturnType<typeof within>) => q.queryByRole("button", { name: "Delete" });

describe("Jobs — expanded-row Delete", () => {
  it("offers Delete on an cronomicon row when the caller may compose", async () => {
    const q = await renderJobs();
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());
  });

  // The server refuses a git-source delete with a 409; offering the button would
  // be offering a dead end, so the row action is gated on source too.
  it("hides Delete on a git row even with the compose capability", async () => {
    const q = await renderJobs();
    expandRow(q, "git-job");
    // The whole action strip is gated: canRun is false here (no session), so a
    // git row expands to detail with no actions at all.
    await waitFor(() => expect(q.getByText("Runs on")).toBeTruthy());
    expect(deleteBtn(q)).toBeNull();
    expect(q.queryByRole("link", { name: "Edit" })).toBeNull();
  });

  it("hides Delete when the compose capability is off", async () => {
    composeOn = false;
    const q = await renderJobs();
    // Positive control: the fetch has landed and compose was genuinely off.
    await capsLanded();
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(q.getByText("Runs on")).toBeTruthy());
    expect(deleteBtn(q)).toBeNull();
  });

  // I-1 (VF-11) — the toolbar's "+ Create" was the one create affordance on this
  // page that was NOT capability-gated, while the empty state's "Create a job"
  // was. A Viewer saw a primary button that led straight to JobComposer's
  // "requires the Compose capability" notice.
  it("gates the toolbar + Create on the same capability as every other create action", async () => {
    const on = await renderJobs();
    await waitFor(() => expect(on.getByRole("link", { name: "+ Create" })).toBeTruthy());
    cleanup();

    composeOn = false;
    const off = await renderJobs();
    // Positive control, as above: compose was genuinely off rather than unread.
    await capsLanded();
    expect(off.queryByRole("link", { name: "+ Create" })).toBeNull();
  });

  // 2.5.0 C11, defect 88: what is created and edited here is the agency in
  // use's, and the server answers 403 to a person who composes elsewhere only.
  // "May compose somewhere" offered + Create, Edit and Delete in an agency where
  // they only view.
  it("offers + Create and Delete only in an agency the person composes in", async () => {
    myAccess.current = {
      grants: [{ role: "composer", allScopes: false, agencyId: "ag-fin", agencyName: "Finance", scopes: [], permissions: ["compose"], groups: [], origin: "group" }],
    };
    inUse.current = { agency: "ag-tax", agencyName: "Tax" };
    const tax = await renderJobs();
    await capsLanded();
    expect(tax.queryByRole("link", { name: "+ Create" })).toBeNull();
    expandRow(tax, "cronomicon-job");
    await waitFor(() => expect(tax.getByText("Runs on")).toBeTruthy());
    expect(deleteBtn(tax)).toBeNull();
    cleanup();

    inUse.current = { agency: "ag-fin", agencyName: "Finance" };
    const fin = await renderJobs();
    await waitFor(() => expect(fin.getByRole("link", { name: "+ Create" })).toBeTruthy());
    expandRow(fin, "cronomicon-job");
    await waitFor(() => expect(deleteBtn(fin)).toBeTruthy());
  });

  // 2.5.0 C12, defect 94: a grant on every agency that carries compose, with no
  // configureApp (so not composeAdmin), composes in every agency; C11's gate
  // asked for an agency grant and hid every action from such a person.
  it("offers + Create and Delete to a composer on every agency without configureApp", async () => {
    myAccess.current = {
      grants: [{ role: "composer", allScopes: true, agencyId: "", agencyName: "", scopes: [], permissions: ["compose"], groups: [], origin: "group" }],
    };
    inUse.current = { agency: "ag-tax", agencyName: "Tax" };
    const q = await renderJobs();
    await waitFor(() => expect(q.getByRole("link", { name: "+ Create" })).toBeTruthy());
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());
  });

  // While the person's access is being read, nothing is offered in an agency.
  it("offers no + Create in an agency while access is still being read", async () => {
    myAccess.current = undefined;
    inUse.current = { agency: "ag-fin", agencyName: "Finance" };
    const q = await renderJobs();
    await capsLanded();
    expect(q.queryByRole("link", { name: "+ Create" })).toBeNull();
  });

  it("confirms before deleting, then DELETEs the expanded job's id", async () => {
    const q = await renderJobs();
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());

    fireEvent.click(deleteBtn(q)!);
    // Nothing is sent on the click alone — the confirm is the commit point.
    expect(deletes).toHaveLength(0);
    expect(q.getByText(/This cannot be undone/)).toBeTruthy();

    fireEvent.click(q.getByRole("button", { name: "Delete Job" }));

    await waitFor(() => expect(deletes).toEqual([{ path: "/jobs/{jobId}", jobId: 1 }]));
    await waitFor(() => expect(q.getByText('Job "cronomicon-job" deleted.')).toBeTruthy());
  });

  it("cancelling the confirm sends nothing", async () => {
    const q = await renderJobs();
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());

    fireEvent.click(deleteBtn(q)!);
    fireEvent.click(q.getByRole("button", { name: "Cancel" }));

    expect(deletes).toHaveLength(0);
    expect(q.queryByText(/This cannot be undone/)).toBeNull();
  });

  // The 409 is the one failure an operator can act on, so it must read as a
  // sentence about sources — not "Delete failed (409)".
  it("turns a 409 into the cronomicon-only explanation", async () => {
    deleteStatus = 409;
    const q = await renderJobs();
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());

    fireEvent.click(deleteBtn(q)!);
    fireEvent.click(q.getByRole("button", { name: "Delete Job" }));

    await waitFor(() =>
      expect(q.getByText(/Only a job built in the app is deleted here: one managed in Git is deleted from its repository\./)).toBeTruthy(),
    );
    // The server's raw message must not be what the operator reads instead.
    expect(q.queryByText(/job is git-managed/)).toBeNull();
    // A failed delete is not announced as a success.
    expect(q.queryByText('Job "cronomicon-job" deleted.')).toBeNull();
  });
});

// GC (v2.2.2, gate closing) — a definition's revision history is listed and
// restored only for a compose ADMINISTRATOR (compose and configureApp on one
// all-agencies grant): GET /definitions/…/revisions is refused for a
// departmental composer, who used to open the dialog and read "could not load
// history". They keep the row's History button — they do compose — disabled
// with the reason (FX-7). Edit and Delete are per-scope compose and unaffected.
// 2.5.0 C7 (C3, SO-2): History is compose on the definition's agency, which the
// server decides, as for Edit and Delete: the button is live for any composer.
describe("Jobs — row History for a composer (SO-2)", () => {
  const history = (q: ReturnType<typeof within>) => q.getByRole("button", { name: "History" }) as HTMLButtonElement;

  it("leaves History live for a departmental composer", async () => {
    const q = await renderJobs();
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(history(q)).toBeTruthy());
    expect(history(q).disabled).toBe(false);
    expect(history(q).title).toBe("");
    expect((deleteBtn(q) as HTMLButtonElement).disabled).toBe(false);
  });
});

// 2.6.0 (question 278): "Download files" on a job, for anyone who sees the
// row: a download is a read. It replaced "Give to an agency…", which was a
// global administrator's. Since 2.6.1 (HO-7) a job built in the app has files
// too (the server writes them), so the button is on every job.
describe("Jobs — download a job's files", () => {
  const download = (q: ReturnType<typeof within>) => q.queryByRole("button", { name: "Download files" });

  it("offers it on a Git job and on a job built in the app, to someone who may do nothing else", async () => {
    composeOn = false;
    const q = await renderJobs();
    await capsLanded();
    expandRow(q, "git-job");
    await waitFor(() => expect(download(q)).toBeTruthy());
    expect(q.queryByRole("button", { name: "Give to an agency…" })).toBeNull();
    expandRow(q, "git-job");
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(q.getByText("Runs on")).toBeTruthy());
    expect(download(q)).toBeTruthy();
  });

  // 2.6.0 DS5: the panel says where a Git-owned job is changed, once the
  // detail (which alone carries its agency) is read; a job built in the app
  // says nothing of the kind.
  it("says a Git job is managed in Git, naming its file and its agency's repository", async () => {
    inUse.current = { agency: "ag-ops", agencyName: "Operations", nameOf: (id) => (id === "ag-ops" ? "Operations" : id) };
    const q = await renderJobs();
    await capsLanded();
    expandRow(q, "git-job");
    // The short form is always in view; the sentence is a fold away.
    const fold = await waitFor(() => q.getByRole("button", { name: "Where it is managed" }));
    expect(q.getAllByText("jobs/git-job.yaml").map((n) => n.parentElement!.textContent)).toContain("Managed in Git: jobs/git-job.yaml");
    expect(fold.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(fold);
    const note = await waitFor(() => q.getAllByRole("note").find((n) => /managed in Git/.test(n.textContent ?? ""))!);
    expect(note.textContent).toBe(
      "This job is managed in Git: read-only here. Change jobs/git-job.yaml in Operations's repository; the next sync brings the change in.",
    );
    expandRow(q, "git-job");
    expandRow(q, "cronomicon-job");
    await waitFor(() => expect(q.getByText("Runs on")).toBeTruthy());
    expect(q.queryAllByRole("note").filter((n) => /managed in Git/.test(n.textContent ?? ""))).toHaveLength(0);
    expect(q.getByText("Built in the app")).toBeTruthy();
  });

  it("offers no Publish link any more", async () => {
    const q = await renderJobs();
    await capsLanded();
    expect(q.queryByRole("link", { name: /Publish to the repository/ })).toBeNull();
  });
});
