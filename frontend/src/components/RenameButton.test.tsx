// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";

// 2.7.1 (the review): Rename… on a definition marked to move to its
// repository is disabled and says why; the server would refuse it.
let mark: unknown = null;
vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async () => ({
        data: { kind: "job", uid: "u1", name: "build", source: "cronomicon", agencyId: "ag", mark, canMark: true, toCheck: [], handover: null },
      })),
    } as unknown as typeof actual.api,
  };
});

import { RenameButton } from "./MoveMark";

afterEach(() => {
  cleanup();
  mark = null;
});

describe("RenameButton", () => {
  it("is enabled on a definition with no mark", async () => {
    render(<RenameButton kind="job" uid="u1" onClick={() => {}} />);
    const btn = screen.getByRole("button", { name: "Rename…" }) as HTMLButtonElement;
    await new Promise((r) => setTimeout(r, 0));
    expect(btn.disabled).toBe(false);
  });

  it("is disabled, with the reason, on one marked to be handed over", async () => {
    mark = { direction: "handover", markedBy: "x", markedAt: "2026-12-20T00:00:00Z" };
    render(<RenameButton kind="job" uid="u1" onClick={() => {}} />);
    const btn = screen.getByRole("button", { name: "Rename…" }) as HTMLButtonElement;
    await waitFor(() => expect(btn.disabled).toBe(true));
    expect(btn.title).toMatch(/withdraw the mark to rename it/);
  });
});

describe("RenameButton after the mark changes", () => {
  it("is enabled again once the panel withdraws the mark", async () => {
    mark = { direction: "handover", markedBy: "x", markedAt: "2026-12-20T00:00:00Z" };
    render(<RenameButton kind="job" uid="u1" onClick={() => {}} />);
    const btn = screen.getByRole("button", { name: "Rename…" }) as HTMLButtonElement;
    await waitFor(() => expect(btn.disabled).toBe(true));
    mark = null;
    window.dispatchEvent(new CustomEvent("cronomicon:move-changed", { detail: { kind: "job", uid: "u1" } }));
    await waitFor(() => expect(btn.disabled).toBe(false));
  });
});
