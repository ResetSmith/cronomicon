// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { components } from "../api/schema";

// Expanding a row mounts RunLog, which fetches the run's log text.
vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: { GET: vi.fn(async () => ({ data: "log line" })) } as unknown as typeof actual.api,
  };
});

import { RecentRuns, showsBy } from "./RecentRuns";
import type { PagerState } from "./ui";

type Run = components["schemas"]["Run"];

afterEach(cleanup);

const RUNS = [
  { traceId: "019f0000-1111-2222-3333-aaaaaaaaaaaa", status: "success", startedAt: "2026-07-14T10:00:00Z", durationMs: 4200, exitCode: 0, manual: true, triggerKind: "manual", triggeredBy: "alice@ex.com", jobName: "deploy-web" },
  { traceId: "019f0000-1111-2222-3333-bbbbbbbbbbbb", status: "danger", startedAt: "2026-07-14T09:00:00Z", durationMs: 2100, exitCode: 1, manual: false, triggerKind: "scheduled", scheduleName: "nightly", jobName: "db-migrate" },
] as unknown as Run[];

describe("RecentRuns", () => {
  it("shows the loading state while runs are in flight", () => {
    render(<RecentRuns runs={[]} loading={true} error={null} />);
    expect(screen.getByText("Loading runs…")).toBeTruthy();
  });

  it("surfaces a fetch error", () => {
    render(<RecentRuns runs={[]} loading={false} error="boom" />);
    expect(screen.getByText("boom")).toBeTruthy();
  });

  it("renders a custom empty state when there are no runs, and owns no caption (EV-1)", () => {
    render(<RecentRuns runs={[]} loading={false} error={null} emptyText="This runner hasn't executed any jobs yet." />);
    expect(screen.getByText("This runner hasn't executed any jobs yet.")).toBeTruthy();
    // The caption is the CALLER's now (it wraps this in a Section), so the
    // component must not render one of its own.
    expect(screen.queryByText("Recent runs")).toBeNull();
  });

  it("renders one row per run with mapped result + By (the caption is the caller's, EV-1)", () => {
    render(<RecentRuns runs={RUNS} loading={false} error={null} />);
    // Result badges go through statusLabel: success→Success, danger→Failed.
    expect(screen.getByText("Success")).toBeTruthy();
    expect(screen.getByText("Failed")).toBeTruthy();
    // "By" column (2.7.2, the shared words): a person, or how it was started.
    expect(screen.getByText("alice@ex.com")).toBeTruthy();
    expect(screen.getByText("Schedule nightly")).toBeTruthy();
    // One data row per run (header row lives in <thead>).
    const bodyRows = document.querySelectorAll("tbody > tr");
    expect(bodyRows.length).toBe(RUNS.length);
  });

  // FX-11 — RunLog's <pre> is 400px tall, so keeping the 340px cap while a row is
  // expanded nested one scrollport inside a shorter one: double scrollbars, and the
  // sticky header painting over the log the operator just opened.
  it("drops the list height cap while a run is expanded", () => {
    const { container } = render(<RecentRuns runs={RUNS} loading={false} error={null} />);
    const scrollport = container.querySelector("table")!.parentElement as HTMLElement;
    expect(scrollport.style.maxHeight).toBe("340px");
    expect(container.querySelector("th")!.style.position).toBe("sticky");

    fireEvent.click(screen.getAllByRole("row")[1]);

    expect(scrollport.style.maxHeight).toBe("");
    expect(container.querySelector("th")!.style.position).toBe("");
  });

  // Server-side paging — the footer renders only once the history outgrows one
  // page (or the operator is already off page 1), and its controls drive the
  // caller-owned pager state.
  describe("pager footer", () => {
    const mkPager = (over: Partial<PagerState> = {}): PagerState => ({
      page: 0,
      setPage: vi.fn(),
      pageSize: 25,
      setPageSize: vi.fn(),
      ...over,
    });

    it("is absent when the runs fit one page", () => {
      render(<RecentRuns runs={RUNS} loading={false} error={null} pager={mkPager()} page={0} total={2} />);
      expect(screen.queryByText("Next →")).toBeNull();
    });

    it("renders and pages forward when the history outgrows a page", () => {
      const pager = mkPager();
      render(<RecentRuns runs={RUNS} loading={false} error={null} pager={pager} page={0} total={60} />);
      fireEvent.click(screen.getByText("Next →"));
      expect(pager.setPage).toHaveBeenCalledWith(1);
    });

    it("stays visible off page 1 even when the tail page is short", () => {
      render(<RecentRuns runs={RUNS} loading={false} error={null} pager={mkPager({ page: 2 })} page={2} total={10} />);
      expect(screen.getByText("← Prev")).toBeTruthy();
    });
  });
});

// A runner's Recent jobs (2026-12-15): the list spans jobs, fills its column
// and pages 25 at a time with no other size offered.
describe("RecentRuns — a list that spans jobs and fills its column", () => {
  const pager: PagerState = { page: 0, setPage: vi.fn(), pageSize: 25, setPageSize: vi.fn() };
  const heads = () => Array.from(document.querySelectorAll("thead th")).map((th) => th.textContent);

  it("names each run's job, and puts a failed run's exit code beside its result instead of in a column", () => {
    render(<RecentRuns runs={RUNS} loading={false} error={null} showJob />);
    expect(heads()).toEqual(["Trace", "Job", "Result", "Started", "Duration", "Triggered By"]);
    expect(screen.getByText("deploy-web")).toBeTruthy();
    expect(screen.getByText("db-migrate")).toBeTruthy();
    expect(screen.getByTitle("Exit code 1").textContent).toBe("1");
    // Without it the columns are as they were.
    cleanup();
    render(<RecentRuns runs={RUNS} loading={false} error={null} />);
    expect(heads()).toEqual(["Trace", "Result", "Started", "Duration", "Exit", "Triggered By"]);
  });

  it("keeps its footer when filling, with one page size and so no size chooser", () => {
    render(<RecentRuns runs={RUNS} loading={false} error={null} pager={pager} page={0} total={2} noun="jobs" fill sizes={[25]} />);
    expect(screen.getByText(/1–2 of 2 jobs/)).toBeTruthy();
    expect(screen.queryByRole("group", { name: "Rows per page" })).toBeNull();
    // Not filling, a single page carries no footer (as before).
    cleanup();
    render(<RecentRuns runs={RUNS} loading={false} error={null} pager={pager} page={0} total={2} />);
    expect(screen.queryByText(/of 2 runs/)).toBeNull();
  });

  it("holds its space when filling with no rows, and grows to an expanded log", () => {
    const { container, rerender } = render(<RecentRuns runs={[]} loading={false} error={null} emptyText="None yet." fill />);
    expect((screen.getByText("None yet.").parentElement as HTMLElement).style.minHeight).toBe("340px");
    rerender(<RecentRuns runs={RUNS} loading={false} error={null} fill />);
    // Collapsed, the rows sit in an absolutely placed scroller, so the column sets the height.
    expect(container.querySelector<HTMLElement>("table")!.parentElement!.style.position).toBe("absolute");
    fireEvent.click(screen.getByText("Success"));
    expect(container.querySelector<HTMLElement>("table")!.parentElement!.style.position).toBe("");
  });

  // 2.7.0 — a job's own runs, given the panel's full width, name the runner
  // that took each; a list that already shows the job (a runner's) does not.
  it("adds a Runner column with showRunner, and not beside a Job column", () => {
    const withRunner = RUNS.map((r, i) => ({ ...r, runnerName: i === 0 ? "edge-runner-1" : undefined })) as Run[];
    const { unmount } = render(<RecentRuns runs={withRunner} loading={false} error={null} showRunner />);
    expect(screen.getByRole("columnheader", { name: "Runner" })).toBeTruthy();
    expect(screen.getByText("edge-runner-1")).toBeTruthy();
    unmount();
    render(<RecentRuns runs={withRunner} loading={false} error={null} showRunner showJob />);
    expect(screen.queryByRole("columnheader", { name: "Runner" })).toBeNull();
  });

  // 2.7.0 — in a narrow column a runner's list drops By before the Job column
  // has nothing left; a job's own list (no Job column) and an unmeasured one keep it.
  it("drops By, not Job, when a list with a Job column is narrow", () => {
    expect(showsBy(true, 520)).toBe(false);
    // 2.7.2: the wider Started column (a date and time) moved the line, and a job's name needs room.
    expect(showsBy(true, 600)).toBe(false);
    expect(showsBy(true, 760)).toBe(true);
    expect(showsBy(true, null)).toBe(true);
    expect(showsBy(false, 300)).toBe(true);
  });
});
