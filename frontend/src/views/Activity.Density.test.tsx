// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.7.0 (the deferred items' item 5): Comfortable (the rows as they were) or
// Compact (one line per entry, the summary cut short with the whole of it on
// hover), kept in this browser under am_activity_density.

const LONG = "settings updated: the relay's sender, its port and three recipients changed";
const ROWS = [
  { id: 1, kind: "config", actor: "alice@corp.example", runnerName: null, summary: LONG, at: "2026-08-25T08:00:00Z" },
  { id: 2, kind: "run-end", outcome: "success", actor: "runner:0198", runnerName: "runner-east", jobName: "nightly", at: "2026-08-25T10:00:00Z" },
];

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/activity") return { data: { items: ROWS, totalItems: ROWS.length, totalPages: 1, page: 1, pageSize: 25 } };
        if (path === "/activity/actors") return { data: { users: [], runners: [], system: [] } };
        if (path === "/me") return { data: { email: "op@ex.com", roles: ["operator"] } };
        return { data: [] };
      }),
    } as unknown as typeof actual.api,
  };
});

import { Activity } from "./Activity";

beforeEach(() => localStorage.clear());
afterEach(cleanup);

const renderFeed = async () => {
  const { container } = render(
    <MemoryRouter>
      <Activity />
    </MemoryRouter>,
  );
  const q = within(container);
  await waitFor(() => expect(q.getByText("nightly")).toBeTruthy());
  return q;
};

describe("Activity — row density", () => {
  it("is Comfortable by default, and Compact puts the summary on the row with the whole of it on hover", async () => {
    const q = await renderFeed();
    expect(q.getByRole("button", { name: "Comfortable" }).getAttribute("aria-pressed")).toBe("true");
    expect(q.getByText(LONG).getAttribute("title")).toBeNull();

    fireEvent.click(q.getByRole("button", { name: "Compact" }));
    expect(q.getByRole("button", { name: "Compact" }).getAttribute("aria-pressed")).toBe("true");
    expect(q.getByText(LONG).getAttribute("title")).toBe(LONG);
    // The runner and the actor stay on the line.
    expect(q.getByText("⚙ runner-east")).toBeTruthy();
    expect(q.getByText("alice@corp.example")).toBeTruthy();
    expect(localStorage.getItem("am_activity_density")).toBe("compact");
  });

  it("remembers Compact in this browser", async () => {
    localStorage.setItem("am_activity_density", "compact");
    const q = await renderFeed();
    expect(q.getByRole("button", { name: "Compact" }).getAttribute("aria-pressed")).toBe("true");
  });
});
