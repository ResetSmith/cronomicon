// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";

// The Data Retention card (LU-15). These knobs were stored-but-inert until the
// nightly sweeper was wired to read them (LU-2), which changes what the UI owes
// the operator: every value posted from here now deletes real rows and real log
// files on the next sweep. So the behaviours worth pinning are the destructive
// ones — that a full blob round-trips rather than a partial one (a dropped key
// would read as 0 = keep forever, silently disabling retention for that table),
// that a negative window can never be posted (its delete cutoff would land in
// the future and empty the table), and that a rejected save says so instead of
// flashing "Saved" over a value the server refused.

const DAYS = { runs: 30, activity: 45, workflowRuns: 60, changeLog: 400, schedulePushes: 365, logFiles: 14 };

let getData: unknown = { retentionDays: DAYS };
const puts: { path: string; body: unknown }[] = [];
let putError: unknown = null;

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async () => ({ data: getData })),
      PUT: vi.fn(async (path: string, opts: { body?: unknown }) => {
        puts.push({ path, body: opts.body });
        return putError ? { error: putError } : { data: getData };
      }),
    } as unknown as typeof actual.api,
  };
});

import { AuditComplianceSection, AuditExportSection } from "./AuditCompliance";

beforeEach(() => {
  puts.length = 0;
  putError = null;
  getData = { retentionDays: DAYS };
});
afterEach(cleanup);

describe("Data Retention card", () => {
  it("shows the stored window for every knob, not a default", async () => {
    // Six independent knobs is the point of LU-2 — before it, two env vars
    // covered five tables. If the card ever collapses them the operator loses
    // the ability to keep the change log longer than run history.
    const { container } = render(<AuditComplianceSection canWrite />);
    const q = within(container);
    await waitFor(() => expect((q.getByLabelText("Run History") as HTMLInputElement).value).toBe("30"));
    expect((q.getByLabelText("Activity Log") as HTMLInputElement).value).toBe("45");
    expect((q.getByLabelText("Workflow Runs") as HTMLInputElement).value).toBe("60");
    expect((q.getByLabelText("Change Log") as HTMLInputElement).value).toBe("400");
    expect((q.getByLabelText("Schedule Pushes") as HTMLInputElement).value).toBe("365");
    expect((q.getByLabelText("Run Log Files") as HTMLInputElement).value).toBe("14");
  });

  it("PUTs the whole retentionDays object, not just the edited knob", async () => {
    // A partial body would arrive at the server with the untouched keys absent,
    // and Go would unmarshal those as 0 — turning every other table's retention
    // off as a side effect of editing one field.
    const { container } = render(<AuditComplianceSection canWrite />);
    const q = within(container);
    await waitFor(() => expect(q.getByLabelText("Run History")).toBeTruthy());

    fireEvent.change(q.getByLabelText("Run History"), { target: { value: "7" } });
    fireEvent.click(q.getByText("Save Changes"));

    await waitFor(() => expect(puts).toHaveLength(1));
    expect(puts[0].path).toBe("/settings/audit-compliance");
    expect(puts[0].body).toEqual({ retentionDays: { ...DAYS, runs: 7 } });
  });

  // 2.7.0: the card is grouped and its explanations fold. That is a drawing:
  // a save of all fourteen windows, written against the ungrouped card, must
  // send the same body, every key in the same order.
  it("saves all fourteen windows, in order, after the regrouping", async () => {
    const ALL = {
      runs: 31, activity: 32, workflowRuns: 33, changeLog: 34, schedulePushes: 35, logFiles: 36, auditLogFiles: 37,
      recycleBin: 38, definitionRevisions: 39, runnerPlacementHistory: 40, archivedLogFiles: 0, hostKeyLedger: 41,
      secretUses: 42, certIssuances: 43,
    };
    getData = { retentionDays: ALL };
    const { container } = render(<AuditComplianceSection canWrite />);
    const q = within(container);
    await waitFor(() => expect((q.getByLabelText("Run History") as HTMLInputElement).value).toBe("31"));
    expect(q.getAllByRole("spinbutton")).toHaveLength(14);
    fireEvent.change(q.getByLabelText("Host Key History"), { target: { value: "90" } });
    fireEvent.click(q.getByText("Save Changes"));
    await waitFor(() => expect(puts).toHaveLength(1));
    expect(JSON.stringify(puts[0].body)).toBe(JSON.stringify({ retentionDays: { ...ALL, hostKeyLedger: 90 } }));
  });

  it("groups the windows in three, with the rest of each explanation behind its ⓘ", async () => {
    const { container } = render(<AuditComplianceSection canWrite />);
    const q = within(container);
    await waitFor(() => expect(q.getByLabelText("Run History")).toBeTruthy());
    const count = (name: string) => within(q.getByRole("group", { name })).getAllByRole("spinbutton").length;
    expect([count("Runs and logs"), count("Audit"), count("Definitions and runners")]).toEqual([4, 6, 4]);
    // The warning that matters stays on the line; the rest opens on request.
    expect(q.getByText(/purged for good when this closes/)).toBeTruthy();
    expect(q.queryByText(/only window here whose expiry destroys a definition/)).toBeNull();
    const bin = q.getByRole("group", { name: "Definitions and runners" });
    fireEvent.click(within(bin).getAllByRole("button", { name: "About this section" })[0]);
    expect(q.getByText(/only window here whose expiry destroys a definition/)).toBeTruthy();
  });

  it("clamps a negative window to 0 rather than posting it", async () => {
    // A negative day count is silently absorbed by the sweeper as "keep
    // forever", the opposite of what typing -1 asks for — so the server rejects
    // it rather than quietly disabling retention. This keeps the form from
    // getting there, and keeps 0 as the one explicit way to say "never delete".
    const { container } = render(<AuditComplianceSection canWrite />);
    const q = within(container);
    await waitFor(() => expect(q.getByLabelText("Run Log Files")).toBeTruthy());

    fireEvent.change(q.getByLabelText("Run Log Files"), { target: { value: "-5" } });
    fireEvent.click(q.getByText("Save Changes"));

    await waitFor(() => expect(puts).toHaveLength(1));
    expect((puts[0].body as { retentionDays: { logFiles: number } }).retentionDays.logFiles).toBe(0);
  });

  it("labels 0 as keep-forever rather than leaving a bare 0", async () => {
    // 0 is not "no retention", it is "never delete" — the opposite reading. The
    // unit column carries that meaning, so it has to change with the value.
    getData = { retentionDays: { ...DAYS, changeLog: 0 } };
    const { container } = render(<AuditComplianceSection canWrite />);
    const q = within(container);
    await waitFor(() => expect((q.getByLabelText("Change Log") as HTMLInputElement).value).toBe("0"));
    expect(q.getAllByText("∞")).toHaveLength(1);
  });

  it("surfaces a rejected save instead of reporting success", async () => {
    putError = { message: "retentionDays.runs must be at most 10000 days (use 0 to keep forever)" };
    const { container } = render(<AuditComplianceSection canWrite />);
    const q = within(container);
    await waitFor(() => expect(q.getByLabelText("Run History")).toBeTruthy());

    fireEvent.click(q.getByText("Save Changes"));

    await waitFor(() => expect(q.getByText(/Save failed/)).toBeTruthy());
    expect(q.getByText(/must be at most 10000 days/)).toBeTruthy();
    expect(q.queryByText("✓ Saved")).toBeNull();
  });
});

// GC (v2.2.2, gate closing) — PUT /settings/audit-compliance and GET
// /audit/export are install-wide: the export is the whole installation's history,
// every agency's included. An administrator of one agency still reads the
// windows (the GET is open to every session) and finds both writes disabled with
// the reason (FX-7), instead of a Save that 403s.
describe("Audit & Compliance — global-administrator gate (GC)", () => {
  // 2.5.0 C7 (C1, CF-5): an agency's administrator exports their agencies'
  // rows from the Agency group's Audit Export; the retention windows are not
  // shown to them (an installation setting). Sign-in events are not offered.
  it("gives an agency's administrator the export alone, live, without sign-in events", async () => {
    const { container } = render(<AuditExportSection />);
    const q = within(container);
    expect(q.queryByLabelText("Run History")).toBeNull();
    expect(q.queryByText("Auth Events")).toBeNull();
    expect(q.getByText(/the agencies you administer/)).toBeTruthy();
    const exp = q.getByRole("button", { name: "Export Audit Trail" }) as HTMLButtonElement;
    expect(exp.disabled).toBe(false);
  });

  it("leaves both enabled, with no reason, for a global administrator", async () => {
    const { container } = render(<AuditComplianceSection canWrite />);
    const q = within(container);
    const runs = (await waitFor(() => q.getByLabelText("Run History"))) as HTMLInputElement;
    expect(runs.closest("fieldset")!.disabled).toBe(false);
    const save = q.getByRole("button", { name: "Save Changes" }) as HTMLButtonElement;
    expect(save.disabled).toBe(false);
    expect(save.title).toBe("");
    const exp = q.getByRole("button", { name: "Export Audit Trail" }) as HTMLButtonElement;
    expect(exp.disabled).toBe(false);
    expect(exp.title).toBe("");
  });
});
