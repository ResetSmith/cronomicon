// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.2 — a job's panel folds its move away, so MovePanel tells the heading
// what the fold would hide.
const view = vi.hoisted(() => ({ current: {} as unknown }));
vi.mock("../api/client", async (orig) => {
  const actual = await orig<typeof import("../api/client")>();
  return { ...actual, api: { ...actual.api, GET: vi.fn(async () => view.current) } as unknown as typeof actual.api };
});
import { MovePanel } from "./MoveMark";

afterEach(cleanup);
const mark = (direction: string) => ({ direction, markedBy: "a@example.com", markedAt: "2026-12-22T00:00:00Z" });
const base = { kind: "job", uid: "u1", name: "nightly", source: "git", agencyId: "ag", canMark: true, toCheck: [] };

describe("MovePanel's state for a folded heading", () => {
  it.each([
    [{ data: base }, null],
    [{ data: { ...base, mark: mark("return") } }, "Marked to be kept in the app"],
    [{ data: { ...base, source: "cronomicon", mark: mark("handover") } }, "Marked to be handed over"],
    [{ data: { ...base, source: "cronomicon", toCheck: ["its schedule"] } }, "⚠ 1 thing to check"],
    [{ data: { ...base, source: "cronomicon", toCheck: ["a", "b"] } }, "⚠ 2 things to check"],
    [{ error: { code: "internal", message: "no" } }, "⚠ its move could not be read"],
  ])("%#: %o", async (answer, want) => {
    view.current = answer;
    const onState = vi.fn();
    const { container } = render(<MemoryRouter><MovePanel kind="job" uid="u1" name="nightly" source="git" onState={onState} /></MemoryRouter>);
    await waitFor(() => expect(container.textContent).not.toMatch(/Loading|^$/));
    await waitFor(() => expect(onState).toHaveBeenLastCalledWith(want));
  });
});
