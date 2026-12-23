// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// The expanded-panel Delete action, mirroring Jobs.Delete.test.tsx: the gate
// (compose capability AND an cronomicon source), the confirm as the commit point,
// and the 409 the server uses to protect git-synced rows being rendered as a
// sentence rather than a status code.

let composeOn = true;
// GC (v2.2.2) — revision history is a compose ADMINISTRATOR's (see the last block).
let composeAdminOn = false;
let deleteStatus = 200;
const deletes: { path: string; workflowId: unknown }[] = [];

const WORKFLOWS = [
  { id: 1, name: "cronomicon-wf", source: "cronomicon", status: "success", steps: [] },
  { id: 2, name: "git-wf", source: "git", status: "success", steps: [] } as Record<string, unknown>,
];

// The list fetch resolves a macrotask late while fetchCapabilities resolves on a
// microtask, and the capability effect is declared first. By the time a row is on
// screen canCompose has been applied — which is what makes asserting the ABSENCE
// of the Delete button sound rather than a race.
const laterTick = () => new Promise((resolve) => setTimeout(resolve, 0));

// The agency in use and the person's access (2.5.0 C11): none unless a test
// sets them.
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
      GET: vi.fn(async (path: string) => {
        if (path === "/workflows") {
          await laterTick();
          return { data: WORKFLOWS };
        }
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: {} })),
      PATCH: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async (path: string, opts: { params?: { path?: { workflowId?: number } } }) => {
        deletes.push({ path, workflowId: opts?.params?.path?.workflowId });
        return deleteStatus === 200
          ? { data: {}, response: { ok: true, status: 200 } }
          : { error: { message: "workflow is git-managed" }, response: { ok: false, status: deleteStatus } };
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
    })),
  };
});

import { Workflows } from "./Workflows";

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

const renderWorkflows = async () => {
  const { container } = render(
    <MemoryRouter>
      <Workflows />
    </MemoryRouter>,
  );
  const q = within(container);
  // Search mode gives the flat results table; the folder browser is irrelevant here.
  fireEvent.change(q.getByPlaceholderText("Search workflows…"), { target: { value: "wf" } });
  await waitFor(() => expect(q.getByText("cronomicon-wf")).toBeTruthy());
  return q;
};

const expandRow = (q: ReturnType<typeof within>, name: string) => {
  const row = q.getByText(name).closest("tr");
  fireEvent.click(row!);
};

const deleteBtn = (q: ReturnType<typeof within>) => q.queryByRole("button", { name: "Delete" });
// The expanded panel is what carries Delete; the "Recent runs" section (the
// embedded per-workflow runs table) is always in it, so it is the marker that
// the panel has actually rendered.
const panelOpen = (q: ReturnType<typeof within>) => q.getByText("Recent runs");

describe("Workflows — expanded-row Delete", () => {
  it("offers Delete on an cronomicon row when the caller may compose", async () => {
    const q = await renderWorkflows();
    expandRow(q, "cronomicon-wf");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());
  });

  it("hides Delete on a git row even with the compose capability", async () => {
    const q = await renderWorkflows();
    expandRow(q, "git-wf");
    await waitFor(() => expect(panelOpen(q)).toBeTruthy());
    expect(deleteBtn(q)).toBeNull();
    // Same gate as Edit, the shipped precedent for cronomicon-only actions. Scoped
    // to this row: Edit lives in the always-visible actions cell, so the OTHER
    // (cronomicon) row legitimately still shows one.
    expect(within(q.getByText("git-wf").closest("tr")!).queryByRole("link", { name: "Edit" })).toBeNull();
  });

  // 2.6.0 (question 278): Download files is a read, offered to whoever sees
  // the row, compose or not. "Give to an agency…" is gone. Since 2.6.1 (HO-7)
  // a workflow built in the app has files too, so the button is on every row.
  it("offers Download files on a git row and on one built in the app, to someone who may not compose", async () => {
    composeOn = false;
    const q = await renderWorkflows();
    expandRow(q, "git-wf");
    await waitFor(() => expect(q.getByRole("button", { name: "Download files" })).toBeTruthy());
    expect(q.queryByRole("button", { name: "Give to an agency…" })).toBeNull();
    expandRow(q, "git-wf");
    expandRow(q, "cronomicon-wf");
    await waitFor(() => expect(panelOpen(q)).toBeTruthy());
    expect(q.getByRole("button", { name: "Download files" })).toBeTruthy();
  });

  // 2.6.0 DS5: the panel says where a Git-owned workflow is changed (the
  // list row carries its file and agency); one built in the app does not.
  it("says a Git workflow is managed in Git, naming its file and its agency's repository", async () => {
    inUse.current = { agency: "ag-ops", agencyName: "Operations", nameOf: (id) => (id === "ag-ops" ? "Operations" : id) };
    // The list row as the server sends it: its file and its agency. The tree
    // shows a Git workflow under its file's name.
    Object.assign(WORKFLOWS[1], { sourcePath: "workflows/git-wf.yaml", ownerAgency: "ag-ops" });
    try {
      const q = await renderWorkflows();
      expandRow(q, "git-wf.yaml");
      // The short form is always in view; the sentence is a fold away, as on a job.
      const fold = await waitFor(() => q.getByRole("button", { name: "Where it is managed" }));
      expect(q.getAllByText("workflows/git-wf.yaml").map((n) => n.parentElement!.textContent)).toContain("Managed in Git: workflows/git-wf.yaml");
      fireEvent.click(fold);
      const note = await waitFor(() => q.getAllByRole("note").find((n) => /managed in Git/.test(n.textContent ?? ""))!);
      expect(note.textContent).toBe(
        "This workflow is managed in Git: read-only here. Change workflows/git-wf.yaml in Operations's repository; the next sync brings the change in.",
      );
      expandRow(q, "git-wf.yaml");
      expandRow(q, "cronomicon-wf");
      await waitFor(() => expect(panelOpen(q)).toBeTruthy());
      expect(q.queryAllByRole("note").filter((n) => /managed in Git/.test(n.textContent ?? ""))).toHaveLength(0);
    } finally {
      delete WORKFLOWS[1].sourcePath;
      delete WORKFLOWS[1].ownerAgency;
    }
  });

  it("hides Delete when the compose capability is off", async () => {
    composeOn = false;
    const q = await renderWorkflows();
    expandRow(q, "cronomicon-wf");
    await waitFor(() => expect(panelOpen(q)).toBeTruthy());
    expect(deleteBtn(q)).toBeNull();
  });

  // I-1 (VF-11) — the toolbar's "+ Create" was the one create affordance on this
  // page that was NOT capability-gated, while the empty state's "Create a
  // workflow" was. A Viewer saw a primary button that led straight to the
  // editor's "requires the Compose capability" notice.
  it("gates the toolbar + Create on the same capability as every other create action", async () => {
    const on = await renderWorkflows();
    await waitFor(() => expect(on.getByRole("link", { name: "+ Create" })).toBeTruthy());
    cleanup();

    composeOn = false;
    const off = await renderWorkflows();
    await waitFor(() => expect(off.queryByText("git-wf")).toBeTruthy());
    expect(off.queryByRole("link", { name: "+ Create" })).toBeNull();
  });

  // 2.5.0 C11, defect 88: + Create and Delete are offered in an agency the person
  // composes in, not wherever they compose somewhere.
  it("offers + Create and Delete only in an agency the person composes in", async () => {
    myAccess.current = {
      grants: [{ role: "composer", allScopes: false, agencyId: "ag-fin", agencyName: "Finance", scopes: [], permissions: ["compose"], groups: [], origin: "group" }],
    };
    inUse.current = { agency: "ag-tax", agencyName: "Tax" };
    const tax = await renderWorkflows();
    await waitFor(() => expect(tax.queryByText("git-wf")).toBeTruthy());
    expect(tax.queryByRole("link", { name: "+ Create" })).toBeNull();
    cleanup();

    inUse.current = { agency: "ag-fin", agencyName: "Finance" };
    const fin = await renderWorkflows();
    await waitFor(() => expect(fin.getByRole("link", { name: "+ Create" })).toBeTruthy());
  });

  it("confirms before deleting, then DELETEs the expanded workflow's id", async () => {
    const q = await renderWorkflows();
    expandRow(q, "cronomicon-wf");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());

    fireEvent.click(deleteBtn(q)!);
    expect(deletes).toHaveLength(0);
    expect(q.getByText(/This cannot be undone/)).toBeTruthy();

    fireEvent.click(q.getByRole("button", { name: "Delete Workflow" }));

    await waitFor(() => expect(deletes).toEqual([{ path: "/workflows/{workflowId}", workflowId: 1 }]));
    await waitFor(() => expect(q.getByText('Workflow "cronomicon-wf" deleted.')).toBeTruthy());
  });

  it("cancelling the confirm sends nothing", async () => {
    const q = await renderWorkflows();
    expandRow(q, "cronomicon-wf");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());

    fireEvent.click(deleteBtn(q)!);
    fireEvent.click(q.getByRole("button", { name: "Cancel" }));

    expect(deletes).toHaveLength(0);
    expect(q.queryByText(/This cannot be undone/)).toBeNull();
  });

  it("turns a 409 into the cronomicon-only explanation", async () => {
    deleteStatus = 409;
    const q = await renderWorkflows();
    expandRow(q, "cronomicon-wf");
    await waitFor(() => expect(deleteBtn(q)).toBeTruthy());

    fireEvent.click(deleteBtn(q)!);
    fireEvent.click(q.getByRole("button", { name: "Delete Workflow" }));

    await waitFor(() =>
      expect(q.getByText(/Only a workflow built in the app is deleted here: one managed in Git is deleted from its repository\./)).toBeTruthy(),
    );
    expect(q.queryByText(/workflow is git-managed/)).toBeNull();
    expect(q.queryByText('Workflow "cronomicon-wf" deleted.')).toBeNull();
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
describe("Workflows — row History for a composer (SO-2)", () => {
  const history = (q: ReturnType<typeof within>) => q.getByRole("button", { name: "History" }) as HTMLButtonElement;

  it("leaves History live for a departmental composer", async () => {
    const q = await renderWorkflows();
    expandRow(q, "cronomicon-wf");
    await waitFor(() => expect(history(q)).toBeTruthy());
    expect(history(q).disabled).toBe(false);
    expect(history(q).title).toBe("");
    expect((deleteBtn(q) as HTMLButtonElement).disabled).toBe(false);
  });
});
