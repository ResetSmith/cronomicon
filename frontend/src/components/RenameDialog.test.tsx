// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// 2.7.1 NM: the rename dialog previews with ?dryRun=1, shows the server's
// report, asks for a tick when files of the repository name the definition,
// and renames with the same body and no dryRun.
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

import { RenameDialog } from "./RenameDialog";

const base = {
  kind: "job",
  uid: "u-build",
  oldName: "build",
  newName: "compile",
  agencyId: "ag-work",
  workflows: [{ uid: "u-flow", name: "flow", agencyId: "ag-work" }],
  otherWorkflows: 0,
  scheduleEntries: 1,
  reactions: 0,
  watching: 2,
  alertRules: 0,
  parkedRuns: 0,
  bindings: 0,
  gitSteps: [],
  gitReactions: [],
  nameOnlySteps: [],
  unpinnedWatchers: 0,
  takesFormerNameOf: [],
};

afterEach(() => {
  cleanup();
  calls.length = 0;
});

describe("RenameDialog", () => {
  it("previews, then renames with the same name and no dry run", async () => {
    report = base;
    const onRenamed = vi.fn();
    render(<RenameDialog kind="job" id={7} name="build" onClose={() => {}} onRenamed={onRenamed} />);
    fireEvent.change(screen.getByLabelText("New name"), { target: { value: "compile" } });
    await screen.findByText("1 workflow that runs it");
    expect(screen.getByText("2 reactions that watch it")).toBeTruthy();
    expect(calls[0]).toMatchObject({ path: "/jobs/{jobId}/rename", query: { dryRun: "1" }, body: { name: "compile" } });
    fireEvent.click(screen.getByRole("button", { name: "Rename" }));
    await waitFor(() => expect(onRenamed).toHaveBeenCalledWith("compile"));
    expect(calls[calls.length - 1]).toMatchObject({ query: {}, body: { name: "compile" } });
  });

  it("asks for a tick when files of the repository name it", async () => {
    report = { ...base, gitSteps: [{ uid: "u-g", name: "gitflow", agencyId: "ag-work", path: "workflows/gitflow.yaml" }] };
    render(<RenameDialog kind="job" id={7} name="build" onClose={() => {}} onRenamed={() => {}} />);
    fireEvent.change(screen.getByLabelText("New name"), { target: { value: "compile" } });
    await screen.findByText("workflows/gitflow.yaml");
    const rename = screen.getByRole("button", { name: "Rename" }) as HTMLButtonElement;
    expect(rename.disabled).toBe(true);
    fireEvent.click(screen.getByLabelText("I will change these files"));
    expect(rename.disabled).toBe(false);
    fireEvent.click(rename);
    await waitFor(() => expect(calls[calls.length - 1]).toMatchObject({ query: {}, body: { name: "compile", gitFilesChanged: true } }));
  });

  it("does not ask the server about a malformed name", async () => {
    report = base;
    render(<RenameDialog kind="workflow" id={3} name="flow" onClose={() => {}} onRenamed={() => {}} />);
    fireEvent.change(screen.getByLabelText("New name"), { target: { value: "Bad Name" } });
    await screen.findByText(/Lowercase letters/);
    await new Promise((r) => setTimeout(r, 500));
    expect(calls).toHaveLength(0);
  });
});
