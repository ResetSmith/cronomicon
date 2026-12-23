// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { JobStatusStrip } from "./JobStatusStrip";
import type { components } from "../../api/schema";

// 2.7.2 — the strip at the top of a job's panel.

type Job = components["schemas"]["Job"];
type Run = components["schemas"]["Run"];

const job = (more: Partial<Job> = {}) => ({ id: 1, name: "nightly", type: "bash", status: "success", ...more }) as Job;
const run = (status: string, durationMs: number | null, more: Partial<Run> = {}) =>
  ({ traceId: `${status}-${durationMs}`, status, durationMs, startedAt: "2026-12-22T02:00:00Z", ...more }) as Run;
const show = (runs: Run[], more: Partial<Parameters<typeof JobStatusStrip>[0]> = {}) =>
  render(<JobStatusStrip job={job()} runs={runs} neverRan={false} {...more} />);
const form = () => document.querySelector("svg[data-form]")?.getAttribute("data-form");

beforeEach(() => localStorage.clear());
afterEach(cleanup);

describe("JobStatusStrip", () => {
  it("draws bars until someone chooses the line, and remembers the choice", () => {
    show([run("success", 1000), run("danger", 2000)]);
    expect(form()).toBe("bars");
    expect(screen.getByRole("button", { name: "Show as bars" }).getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(screen.getByRole("button", { name: "Show as a line" }));
    expect(form()).toBe("line");
    expect(document.querySelector("svg[data-form] polyline")).toBeTruthy();
    cleanup();
    show([run("success", 1000), run("danger", 2000)]);
    expect(form()).toBe("line");
    fireEvent.click(screen.getByRole("button", { name: "Show as bars" }));
    expect(form()).toBe("bars");
    expect(document.querySelector("svg[data-form] polyline")).toBeNull();
  });

  it("falls back to bars on a stored value it does not know", () => {
    localStorage.setItem("am_job_trend", "pie");
    show([run("success", 1000)]);
    expect(form()).toBe("bars");
  });

  it("counts finished runs only: not a wait, a run going on, or a suppressed start", () => {
    show([run("queued", null), run("running", 500), run("skipped", 0), run("danger", 3000), run("warning", 2000), run("success", 1000)]);
    expect(screen.getByText("1 of the last 3")).toBeTruthy();
    expect(screen.getByRole("img", { name: "How long the last 3 runs took, oldest first; 1 succeeded" })).toBeTruthy();
  });

  it("counts a finished run that has no duration, and draws and averages without it", () => {
    show([run("danger", null), run("success", 1000), run("success", 3000)]);
    expect(screen.getByText("Last run failed")).toBeTruthy();
    expect(screen.getByText("2 of the last 3").parentElement!.textContent).toBe("2 of the last 3 succeeded, 2s on average");
    expect(screen.getByRole("img", { name: "How long 2 of the last 3 runs took, oldest first; 2 succeeded" })).toBeTruthy();
    cleanup();
    show([run("danger", null)]);
    expect(screen.getByText("0 of the last 1").parentElement!.textContent).toBe("0 of the last 1 succeeded");
    expect(form()).toBeUndefined();
  });

  it("says why the last run failed, in words", () => {
    show([run("danger", 1000, { statusReason: "timed_out", statusReasonText: "it ran past its timeout, and was ended" } as Partial<Run>)]);
    expect(screen.getByText("Last run failed")).toBeTruthy();
    expect(screen.getByText("it ran past its timeout, and was ended").getAttribute("title")).toBe("timed_out");
  });

  it("does not call a suppressed start the last run", () => {
    show([run("skipped", null), run("success", 1000)]);
    expect(screen.getByText("Last run succeeded")).toBeTruthy();
    cleanup();
    show([run("skipped", null)]);
    expect(screen.getByText("No recent run")).toBeTruthy();
    expect(form()).toBeUndefined();
  });

  it.each([
    ["running", "Running now"],
    ["queued", "Waiting to start"],
    ["warning", "Last run ended with a warning"],
    ["cancelled", "Last run: Cancelled"],
  ])("says %s as %s", (status, words) => {
    show([run(status, null)]);
    expect(screen.getByText(words)).toBeTruthy();
  });

  it("says a job has not run, that its runs could not be read, and never the first for the second", () => {
    show([], { neverRan: true });
    expect(screen.getByText("Has not run yet")).toBeTruthy();
    cleanup();
    show([], { error: "no answer" });
    expect(screen.getByText("Its runs could not be read: no answer")).toBeTruthy();
    expect(screen.queryByText("Has not run yet")).toBeNull();
  });

  it("says a paused job is paused, and one with no schedule has no next run", () => {
    show([], { job: job({ status: "paused", nextRunAt: "2026-12-23T02:00:00Z" } as Partial<Job>) });
    expect(screen.getByText("Paused")).toBeTruthy();
    cleanup();
    show([]);
    expect(screen.getByText("None scheduled")).toBeTruthy();
  });
});
