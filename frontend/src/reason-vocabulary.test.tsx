// @vitest-environment jsdom
import { describe, it, expect } from "vitest";
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { cleanup, render, screen } from "@testing-library/react";
import { Reason } from "./components/Reason";

// 2.7.2 P12-1: a reason has words, from one table, on the server
// (internal/runreason). Five screens each took the underscores out of a code
// themselves ("Failed (executor lost)"); two of them did it to sentences too,
// and so to the names in them. components/Reason.tsx draws a reason; this scan
// fails on a screen that rewrites one, or draws the stored value by itself.
const SRC = join(__dirname);
function files(dir: string): string[] {
  return readdirSync(dir).flatMap((f) => {
    const p = join(dir, f);
    if (statSync(p).isDirectory()) return files(p);
    return /\.tsx?$/.test(f) && !/\.test\.|schema\.d/.test(f) ? [p] : [];
  });
}
const REWRITES = /\b(statusReason|queuedReason|lastSkipReason|reason)\b[^\n;]{0,24}\.replace\(\s*\/_/;
const DRAWS_STORED = />[^<\n]*\{[\w.?]*\b(statusReason|lastSkipReason)\b[^}\n=]*\}/;

describe("a run's reason is drawn by <Reason>", () => {
  it("no screen turns a code into words, or draws the stored one", () => {
    const bad: string[] = [];
    let read = 0;
    for (const f of files(SRC)) {
      if (f.endsWith("components/Reason.tsx")) continue;
      const text = readFileSync(f, "utf8");
      if (/statusReason|lastSkipReason/.test(text)) read++;
      text.split("\n").forEach((line, i) => {
        if (REWRITES.test(line) || DRAWS_STORED.test(line)) bad.push(`${f.slice(SRC.length + 1)}:${i + 1} ${line.trim()}`);
      });
    }
    expect(read).toBeGreaterThan(3);
    expect(bad).toEqual([]);
  });

  it("the patterns find what they are for", () => {
    expect(REWRITES.test('Reason: {r.statusReason.replace(/_/g, " ")}')).toBe(true);
    expect(REWRITES.test('value: (j.queuedReason ?? "").replace(/_/g, " ")')).toBe(true);
    expect(DRAWS_STORED.test("<div>Reason: {r.statusReason}</div>")).toBe(true);
    expect(DRAWS_STORED.test("<Reason stored={r.statusReason} text={r.statusReasonText} />")).toBe(false);
  });

  it("shows the words with the code as the tooltip, and a sentence as it is", () => {
    const { container } = render(<Reason stored="runner_lost" text="its runner stopped answering" />);
    expect(screen.getByText("its runner stopped answering").title).toBe("runner_lost");
    expect(container.textContent).not.toContain("runner_lost");
    cleanup();
    const plain = render(<Reason stored="Skipped: paused on ops_nightly" />);
    expect(plain.container.textContent).toBe("Skipped: paused on ops_nightly");
    cleanup();
    expect(render(<Reason stored={null} />).container.textContent).toBe("");
    cleanup();
    // The untrue sentence stored before 2.7.2 is reworded, and not left as hover text.
    render(<Reason stored="Skipped: an earlier step in the workflow failed" text="Skipped: the workflow's branch took its other arm" />);
    expect(screen.getByText(/took its other arm/).title).toBe("");
    cleanup();
    const long = "connection refused ".repeat(40);
    render(<Reason stored={long} text="connection refused…" />);
    expect(screen.getByText("connection refused…").title).toBe(long);
  });
});
