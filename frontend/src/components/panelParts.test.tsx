// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { LastRunCell, NextRunCell, OwnerWords, PanelBar, PanelStack, StatusStrip, StripFact, StripState, TrendCell } from "./panelParts";
import { Section } from "./ui";

// 2.7.2 — the pieces every expanded row is drawn from.

beforeEach(() => localStorage.clear());
afterEach(cleanup);

const run = (status: string, over: object = {}) => ({ traceId: `t-${status}`, status, startedAt: "2026-12-20T10:00:00Z", durationMs: 60_000, ...over });
const last = (runs: object[], over: object = {}) =>
  render(<LastRunCell runs={runs as never} neverRan={false} how="Run it to start recording history." {...over} />).container;
/** The cell is tinted: a gradient of its tone over the sheet. */
const tinted = (el: Element) => /gradient/.test((el.firstElementChild as HTMLElement).getAttribute("style") ?? "");

describe("LastRunCell", () => {
  it.each([
    ["success", "Last run succeeded"],
    ["danger", "Last run failed"],
    ["warning", "Last run ended with a warning"],
    ["running", "Running now"],
    ["queued", "Waiting to start"],
  ])("says how a run that is %s went", (status, words) => {
    last([run(status)]);
    expect(screen.getByText(words)).toBeTruthy();
  });

  it("passes a suppressed start by: it is not a run", () => {
    last([run("skipped"), run("success")]);
    expect(screen.getByText("Last run succeeded")).toBeTruthy();
  });

  it("gives the stored reason of one that failed, not of one still waiting", () => {
    const why = { statusReason: "timed_out", statusReasonText: "It ran past its timeout" };
    last([run("danger", why)]);
    expect(screen.getByText("It ran past its timeout")).toBeTruthy();
    cleanup();
    last([run("queued", why)]);
    expect(screen.queryByText("It ran past its timeout")).toBeNull();
  });

  it("claims nothing, in no colour, where there is no run to judge", () => {
    expect(tinted(last([], { neverRan: true }))).toBe(false);
    expect(screen.getByText("Has not run yet")).toBeTruthy();
    cleanup();
    expect(tinted(last([], { loading: true }))).toBe(false);
    expect(screen.queryByText("Has not run yet")).toBeNull();
    cleanup();
    expect(tinted(last([], { error: "boom" }))).toBe(false);
    expect(screen.getByText("Its runs could not be read: boom")).toBeTruthy();
    expect(screen.queryByText("No recent run")).toBeNull();
  });
});

describe("NextRunCell", () => {
  it("says paused before any time", () => {
    render(<NextRunCell paused at="2026-12-24T00:00:00Z" />);
    expect(screen.getByText("Paused")).toBeTruthy();
    expect(screen.queryByText(/Dec 2/)).toBeNull();
  });
  it("says when nothing is scheduled", () => {
    render(<NextRunCell paused={false} at={null} />);
    expect(screen.getByText("None scheduled")).toBeTruthy();
  });
});

describe("TrendCell", () => {
  it("is absent until a run has finished", () => {
    expect(render(<TrendCell runs={[run("running", { durationMs: null })] as never} />).container.innerHTML).toBe("");
  });
  it("keeps one choice of form for every panel", () => {
    const runs = [run("success"), run("danger")] as never;
    render(<TrendCell runs={runs} />);
    fireEvent.click(screen.getByRole("button", { name: "Show as a line" }));
    cleanup();
    render(<TrendCell runs={runs} />);
    expect(screen.getByRole("button", { name: "Show as a line" }).getAttribute("aria-pressed")).toBe("true");
  });
});

describe("the panel's frame", () => {
  it("tints a state and never a plain fact", () => {
    expect(tinted(render(<StripState tone="#ff0000" title="Offline" />).container)).toBe(true);
    cleanup();
    expect(tinted(render(<StripFact label="Runners" value="Any runner of Finance" />).container)).toBe(false);
  });
  it("draws its headings plain", () => {
    render(
      <PanelStack>
        <PanelBar>
          <OwnerWords source="git" sourcePath="jobs/a.yaml" />
        </PanelBar>
        <StatusStrip>
          <StripFact label="Hosts" value={3} />
        </StatusStrip>
        <Section title="Tags" collapseId="t.tags">x</Section>
      </PanelStack>,
    );
    expect(screen.getByText(/^Managed in Git/).textContent).toBe("Managed in Git: jobs/a.yaml");
    expect(screen.getByRole("button", { name: "Tags" }).parentElement!.textContent).toMatch(/^Tags.*[▼▶]$/);
  });
});
