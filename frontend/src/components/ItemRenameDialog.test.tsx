// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// 2.7.1 SR: the scope and key rename dialog previews with ?dryRun=1, shows the
// server's report, asks for a tick when Git job files name the item, and
// renames with the same body and no dryRun.
type Call = { path: string; query?: unknown; body?: unknown };
const calls: Call[] = [];
let report: Record<string, unknown> = {};

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      POST: vi.fn(async (path: string, init: { params: { query?: unknown }; body?: unknown }) => {
        calls.push({ path, query: init.params.query, body: init.body });
        return { data: { ...report, dryRun: !!(init.params.query as { dryRun?: string })?.dryRun } };
      }),
    } as unknown as typeof actual.api,
  };
});

import { ItemRenameDialog } from "./ItemRenameDialog";

const scopeBase = {
  kind: "scope",
  id: "s1",
  oldName: "work-hosts",
  newName: "prod-hosts",
  agencyId: "ag",
  jobs: [{ uid: "u1", name: "deploy", agencyId: "ag" }],
  rows: [{ kind: "secret", key: "DB_PASS", agencyId: "ag" }],
  waitingRuns: 2,
  deferredRuns: 0,
  revisions: 0,
  gitJobs: [],
  localInventory: [],
  stopReaching: [],
  alreadyJobs: [],
  alreadyRows: [],
  alreadyRuns: 0,
};

const keyBase = {
  kind: "key",
  id: "k1",
  oldName: "deploy",
  newName: "deploy_prod",
  agencyId: "ag",
  others: 0,
  bindings: [{ ownerKind: "job", ownerName: "app", agencyId: "ag", as: "deploy" }],
  loginJobs: [],
  waitingRuns: 0,
  deferredRuns: 0,
  hostRecords: [],
  revisions: 0,
  gitJobs: [],
  inventories: [],
  alreadyBindings: [],
  alreadyJobs: [],
  alreadyRuns: 0,
};

afterEach(() => {
  cleanup();
  calls.length = 0;
});

describe("ItemRenameDialog", () => {
  it("previews a scope's rename, then renames with no dry run", async () => {
    report = scopeBase;
    const onRenamed = vi.fn();
    render(<ItemRenameDialog kind="scope" id="s1" name="work-hosts" onClose={() => {}} onRenamed={onRenamed} />);
    fireEvent.change(screen.getByLabelText("New name"), { target: { value: "prod-hosts" } });
    await screen.findByText("1 job");
    expect(screen.getByText("1 secret")).toBeTruthy();
    expect(screen.getByText("2 waiting runs")).toBeTruthy();
    expect(calls[0]).toMatchObject({ path: "/scopes/{scopeId}/rename", query: { dryRun: "1" }, body: { name: "prod-hosts" } });
    fireEvent.click(screen.getByRole("button", { name: "Rename" }));
    await waitFor(() => expect(onRenamed).toHaveBeenCalledWith("prod-hosts"));
    expect(calls[1]).toMatchObject({ query: {}, body: { name: "prod-hosts", gitFilesChanged: false } });
  });

  it("needs the tick when Git job files name the scope", async () => {
    report = { ...scopeBase, gitJobs: [{ uid: "g", name: "nightly", agencyId: "ag", path: "jobs/nightly.yaml" }] };
    render(<ItemRenameDialog kind="scope" id="s1" name="work-hosts" onClose={() => {}} onRenamed={() => {}} />);
    fireEvent.change(screen.getByLabelText("New name"), { target: { value: "prod-hosts" } });
    await screen.findByText("jobs/nightly.yaml");
    const btn = screen.getByRole("button", { name: "Rename" }) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    fireEvent.click(screen.getByLabelText("I will change these files"));
    expect(btn.disabled).toBe(false);
  });

  it("says a key's scripts keep reading the old name, and refuses a label no binding could name", async () => {
    report = keyBase;
    render(<ItemRenameDialog kind="key" id="k1" name="deploy" onClose={() => {}} onRenamed={() => {}} />);
    fireEvent.change(screen.getByLabelText("New label"), { target: { value: "has-dash" } });
    expect(screen.getByText(/the label is part of a variable name/)).toBeTruthy();
    fireEvent.change(screen.getByLabelText("New label"), { target: { value: "deploy_prod" } });
    await screen.findByText("Scripts keep reading the old name");
    expect(screen.getByText("CRONOMICON_KEY_deploy")).toBeTruthy();
    expect(calls.every((c) => c.path === "/ssh/credentials/{credentialId}/rename")).toBe(true);
    expect(calls.some((c) => (c.body as { name: string }).name === "has-dash")).toBe(false);
  });
});
