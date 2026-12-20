// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// 2.6.1 HO5: the mark's state, its button and its dialogs, read from
// GET /moves/{kind}/{uid} in the server's shape; each definition ticked in
// the handover dialog is its own PUT, and a partial success reads as partial.
type Call = { method: string; path: string; uid: unknown; body?: unknown; query?: unknown };
const calls: Call[] = [];
let view: Record<string, unknown> = {};
let putAnswers: Record<string, { data?: unknown; error?: { code: string; message: string } }> = {};
let getError: { code: string; message: string } | null = null;
let deleteError: { code: string; message: string } | null = null;

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  const rec = (method: string) =>
    vi.fn(async (path: string, init: { params: { path: { kind: string; uid: string }; query?: unknown }; body?: unknown }) => {
      calls.push({ method, path, uid: init.params.path.uid, ...(init.body ? { body: init.body } : {}), ...(init.params.query ? { query: init.params.query } : {}) });
      if (method === "GET" && path.endsWith("/download")) return { data: new Blob(["zip"]) };
      if (method === "GET") return getError ? { error: getError } : { data: view };
      if (method === "DELETE") return deleteError ? { error: deleteError } : { data: undefined };
      const a = putAnswers[init.params.path.uid];
      if (a) return a;
      const body = init.body as { direction: string };
      return { data: { ...view, mark: { direction: body.direction, markedBy: "me@example.com", markedAt: "2026-12-13T10:00:00Z" } } };
    });
  return {
    ...actual,
    api: { GET: rec("GET"), PUT: rec("PUT"), DELETE: rec("DELETE") } as unknown as typeof actual.api,
  };
});

import { MoveEditorNote, MovePanel, RenameButton } from "./MoveMark";

const appJob = (over: Record<string, unknown> = {}) => ({
  kind: "job",
  uid: "u-load",
  name: "load",
  source: "cronomicon",
  agencyId: "ag-fin",
  mark: null,
  canMark: true,
  toCheck: [],
  handover: {
    allowed: true,
    uses: [
      { kind: "schedule", name: "nightly", uid: "s-n" },
      { kind: "schedule", name: "weekly", uid: "s-w", marked: true },
      { kind: "job", name: "helper", uid: "u-h" },
    ],
    statedBy: [{ kind: "workflow", name: "chain", what: "a step says jobSource: cronomicon" }],
    callers: "A caller of the trigger route that names this definition's source (?source=cronomicon) must change.",
  },
  return: null,
  ...over,
});

const gitJob = (over: Record<string, unknown> = {}) => ({
  kind: "job",
  uid: "u-git",
  name: "feed",
  source: "git",
  agencyId: "ag-fin",
  mark: null,
  canMark: true,
  toCheck: [],
  handover: null,
  return: { allowed: true, statedBy: [], callers: "A caller ... (?source=git) must change." },
  ...over,
});

afterEach(() => {
  cleanup();
  calls.length = 0;
  view = {};
  putAnswers = {};
  getError = null;
  deleteError = null;
});

describe("the handover", () => {
  it("marks the definition and each ticked one it uses, one request each, and offers the download", async () => {
    view = appJob();
    render(<MovePanel kind="job" uid="u-load" name="load" download={{ kind: "job", id: 7, name: "load" }} />);
    fireEvent.click(await screen.findByRole("button", { name: "Hand over to its repository…" }));
    expect(screen.getByText(/the workflow chain: a step says jobSource: cronomicon/)).toBeTruthy();
    expect(screen.getByText(/\?source=cronomicon/)).toBeTruthy();
    expect(screen.getByText(/marked already/)).toBeTruthy();
    // Unticked, the helper job stays in the app: the dialog says what that means.
    fireEvent.click(screen.getByLabelText(/the job helper/));
    expect(screen.getByText(/the job helper stay built in the app, and the repository's file will refer to a definition/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Mark to hand over" }));
    await screen.findByText(/Marked\. Download the files/);
    const puts = calls.filter((c) => c.method === "PUT");
    expect(puts.map((p) => p.uid)).toEqual(["u-load", "s-n"]);
    expect(puts.every((p) => (p.body as { direction: string }).direction === "handover")).toBe(true);
    expect(screen.getByRole("button", { name: "Download files" })).toBeTruthy();
    // The panel now says it is marked, from the PUT's answer (no second read).
    expect(calls.filter((c) => c.method === "GET")).toHaveLength(1);
    const closes = screen.getAllByRole("button", { name: "Close" });
    fireEvent.click(closes[closes.length - 1]); // the footer's (the dialog has its own close too)
    expect(screen.getByText("Marked to be handed over")).toBeTruthy();
    expect(screen.getByText(/download it again after any edit here/)).toBeTruthy();
  });

  it("downloads the handover's files alone: what is marked to go (handover=1)", async () => {
    view = appJob();
    const created = vi.fn(() => "blob:x");
    Object.assign(URL, { createObjectURL: created, revokeObjectURL: vi.fn() });
    render(<MovePanel kind="job" uid="u-load" name="load" download={{ kind: "job", id: 7, name: "load" }} />);
    fireEvent.click(await screen.findByRole("button", { name: "Hand over to its repository…" }));
    expect(screen.getByText(/The download holds the files of the definitions marked to go, and nothing else/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Mark to hand over" }));
    await screen.findByText(/Marked\. Download the files/);
    fireEvent.click(screen.getByRole("button", { name: "Download files" }));
    await waitFor(() => expect(created).toHaveBeenCalled());
    const dl = calls.find((c) => c.path === "/jobs/{jobId}/download");
    expect(dl?.query).toEqual({ handover: "1" });
  });

  it("offers a marked definition's handover files on its panel, for a download after an edit", async () => {
    view = appJob({ mark: { direction: "handover", markedBy: "me@example.com", markedAt: "2026-12-13T10:00:00Z" } });
    Object.assign(URL, { createObjectURL: vi.fn(() => "blob:x"), revokeObjectURL: vi.fn() });
    render(<MovePanel kind="job" uid="u-load" name="load" download={{ kind: "job", id: 7, name: "load" }} />);
    fireEvent.click(await screen.findByRole("button", { name: "Download the handover's files" }));
    await waitFor(() => expect(calls.some((c) => c.path === "/jobs/{jobId}/download")).toBe(true));
    expect(calls.find((c) => c.path === "/jobs/{jobId}/download")?.query).toEqual({ handover: "1" });
    expect(screen.getByText(/Download the handover's files, below\) and commit that one/)).toBeTruthy();
    cleanup();
    // Not marked, or with no download to offer: no such button.
    view = appJob();
    render(<MovePanel kind="job" uid="u-load" name="load" download={{ kind: "job", id: 7, name: "load" }} />);
    await screen.findByRole("button", { name: "Hand over to its repository…" });
    expect(screen.queryByRole("button", { name: "Download the handover's files" })).toBeNull();
  });

  it("says a partial success is partial, naming what was refused", async () => {
    view = appJob();
    putAnswers = { "s-n": { error: { code: "forbidden", message: "insufficient permissions" } } };
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    fireEvent.click(await screen.findByRole("button", { name: "Hand over to its repository…" }));
    fireEvent.click(screen.getByRole("button", { name: "Mark to hand over" }));
    await screen.findByText("Marked in part.");
    expect(screen.getByText(/the schedule nightly: not marked: insufficient permissions/)).toBeTruthy();
    expect(screen.getByText(/the job helper: marked/)).toBeTruthy();
  });

  it("disables the button with the server's reason, or the permission's", async () => {
    view = appJob({ handover: { ...appJob().handover as object, allowed: false, refusal: { code: "no_repository", message: "its agency has no repository to hand it to" } } });
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    const btn = await screen.findByRole("button", { name: "Hand over to its repository…" });
    expect((btn as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("its agency has no repository to hand it to")).toBeTruthy();
    cleanup();
    view = appJob({ canMark: false });
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    expect(((await screen.findByRole("button", { name: "Hand over to its repository…" })) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText(/needs Create jobs & workflows on its agency/)).toBeTruthy();
  });

  it("withdraws a mark", async () => {
    view = appJob({ mark: { direction: "handover", markedBy: "a@example.com", markedAt: "2026-12-01T00:00:00Z" } });
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    const withdraw = await screen.findByRole("button", { name: "Withdraw the handover" });
    view = appJob(); // the server's answer once it is withdrawn
    fireEvent.click(withdraw);
    await waitFor(() => expect(calls.some((c) => c.method === "DELETE" && c.uid === "u-load")).toBe(true));
    await screen.findByRole("button", { name: "Hand over to its repository…" });
  });
});

describe("the return", () => {
  it("marks a Git definition to be kept in the app, saying how to undo a handover", async () => {
    view = gitJob();
    render(<MovePanel kind="job" uid="u-git" name="feed" />);
    fireEvent.click(await screen.findByRole("button", { name: "Keep in the app when its file is removed…" }));
    expect(screen.getByText(/not a revert of the commit that added the file/)).toBeTruthy();
    expect(screen.getByText(/it still moves, and the sync says what to check/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Mark to keep in the app" }));
    await screen.findByText("Marked to be kept in the app");
    expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ direction: "return" });
  });

  it("disables the mark with the editor's reason", async () => {
    view = gitJob({ return: { allowed: false, statedBy: [], callers: "", refusal: { code: "cannot_keep_in_app", message: "the job feed cannot be kept in the app as its file says it: scriptRef is required" } } });
    render(<MovePanel kind="job" uid="u-git" name="feed" />);
    const btn = await screen.findByRole("button", { name: "Keep in the app when its file is removed…" });
    expect((btn as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText(/scriptRef is required/)).toBeTruthy();
  });
});

describe("what a definition kept in the app has to check", () => {
  it("is said on the panel and in the editor until it is saved", async () => {
    view = appJob({ toCheck: ["its file changed after it was marked"] });
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    expect(await screen.findByText("its file changed after it was marked")).toBeTruthy();
    expect(screen.getByText(/Open it in its editor and save it/)).toBeTruthy();
    cleanup();
    render(<MoveEditorNote kind="job" uid="u-load" />);
    expect(await screen.findByText(/Saving it here runs every check the editor has/)).toBeTruthy();
  });

  it("the editor says a marked definition's download is stale after an edit", async () => {
    view = appJob({ mark: { direction: "handover", markedBy: "a", markedAt: "2026-12-01T00:00:00Z" } });
    render(<MoveEditorNote kind="job" uid="u-load" />);
    expect(await screen.findByText(/download it again after this edit/)).toBeTruthy();
  });
});

describe("what the review of HO5 found", () => {
  it("marks nothing it uses when the definition itself is refused, and offers no download", async () => {
    view = appJob();
    putAnswers = { "u-load": { error: { code: "in_recycle_bin", message: "the job load is in the recycle bin: restore it first" } } };
    render(<MovePanel kind="job" uid="u-load" name="load" download={{ kind: "job", id: 7, name: "load" }} />);
    fireEvent.click(await screen.findByRole("button", { name: "Hand over to its repository…" }));
    fireEvent.click(screen.getByRole("button", { name: "Mark to hand over" }));
    await screen.findByText("Nothing was marked.");
    expect(screen.getByText(/the job load: not marked: the job load is in the recycle bin/)).toBeTruthy();
    expect(calls.filter((c) => c.method === "PUT").map((c) => c.uid)).toEqual(["u-load"]);
    expect(screen.queryByRole("button", { name: "Download files" })).toBeNull();
  });

  it("reads the move again after a withdrawal, and says when it fails", async () => {
    view = appJob({ mark: { direction: "handover", markedBy: "a", markedAt: "2026-12-01T00:00:00Z" } });
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    expect(await screen.findByText(/Withdrawing this mark leaves the marks of what it uses/)).toBeTruthy();
    view = appJob();
    fireEvent.click(screen.getByRole("button", { name: "Withdraw the handover" }));
    await screen.findByRole("button", { name: "Hand over to its repository…" });
    expect(calls.filter((c) => c.method === "GET")).toHaveLength(2);
    cleanup();
    view = appJob({ mark: { direction: "handover", markedBy: "a", markedAt: "2026-12-01T00:00:00Z" } });
    deleteError = { code: "not_marked", message: "the job load is not marked" };
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    fireEvent.click(await screen.findByRole("button", { name: "Withdraw the handover" }));
    expect(await screen.findByText(/the job load is not marked/)).toBeTruthy();
  });

  it("says why a withdrawal is not offered, and when the move cannot be read", async () => {
    view = appJob({ canMark: false, mark: { direction: "handover", markedBy: "a", markedAt: "2026-12-01T00:00:00Z" } });
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    expect(((await screen.findByRole("button", { name: "Withdraw the handover" })) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText(/Withdrawing the mark needs Create jobs & workflows on its agency/)).toBeTruthy();
    cleanup();
    getError = { code: "db_error", message: "database is locked" };
    render(<MovePanel kind="job" uid="u-load" name="load" />);
    expect(await screen.findByText(/Its move could not be read: database is locked/)).toBeTruthy();
  });

  it("the editor's note reads the move again after a save", async () => {
    view = appJob({ toCheck: ["its file changed after it was marked"] });
    const { rerender } = render(<MoveEditorNote kind="job" uid="u-load" refreshKey={0} />);
    expect(await screen.findByText("its file changed after it was marked")).toBeTruthy();
    view = appJob();
    rerender(<MoveEditorNote kind="job" uid="u-load" refreshKey={1} />);
    await waitFor(() => expect(screen.queryByText("its file changed after it was marked")).toBeNull());
  });
});

// 2.7.1 (the second review): the panel's Rename… reads the mark for itself,
// so it follows what the panel does to it. Withdrawing the mark, which is
// what the disabled button's reason tells the person to do, enables it
// without the row being collapsed and opened again; marking disables it.
describe("Rename… beside the panel", () => {
  const rename = () => screen.getByRole("button", { name: "Rename…" }) as HTMLButtonElement;

  it("is enabled once the panel withdraws the mark", async () => {
    view = appJob({ mark: { direction: "handover", markedBy: "a", markedAt: "2026-12-01T00:00:00Z" } });
    render(
      <>
        <RenameButton kind="job" uid="u-load" onClick={() => {}} />
        <MovePanel kind="job" uid="u-load" name="load" />
      </>,
    );
    await waitFor(() => expect(rename().disabled).toBe(true));
    expect(rename().title).toMatch(/withdraw the mark to rename it/);
    view = appJob();
    fireEvent.click(await screen.findByRole("button", { name: "Withdraw the handover" }));
    await waitFor(() => expect(rename().disabled).toBe(false));
    expect(rename().title).toBe("");
  });

  it("is disabled once the panel marks the definition", async () => {
    view = appJob();
    render(
      <>
        <RenameButton kind="job" uid="u-load" onClick={() => {}} />
        <MovePanel kind="job" uid="u-load" name="load" />
      </>,
    );
    fireEvent.click(await screen.findByRole("button", { name: "Hand over to its repository…" }));
    expect(rename().disabled).toBe(false);
    view = appJob({ mark: { direction: "handover", markedBy: "me@example.com", markedAt: "2026-12-13T10:00:00Z" } });
    fireEvent.click(screen.getByRole("button", { name: "Mark to hand over" }));
    await waitFor(() => expect(rename().disabled).toBe(true));
  });

  it("does not follow another definition's mark", async () => {
    view = appJob();
    render(<RenameButton kind="job" uid="u-load" onClick={() => {}} />);
    await waitFor(() => expect(calls.filter((c) => c.method === "GET")).toHaveLength(1));
    window.dispatchEvent(new CustomEvent("cronomicon:move-changed", { detail: { kind: "job", uid: "u-other" } }));
    window.dispatchEvent(new CustomEvent("cronomicon:move-changed", { detail: { kind: "workflow", uid: "u-load" } }));
    await new Promise((r) => setTimeout(r, 20));
    expect(calls.filter((c) => c.method === "GET")).toHaveLength(1);
  });
});
