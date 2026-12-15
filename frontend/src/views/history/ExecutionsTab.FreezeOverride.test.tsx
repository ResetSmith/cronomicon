// @vitest-environment jsdom
// 2.5.9 FO-6 (the review of FO2, finding 7): a run started during a freeze is
// marked on its History row, with who, why and which in the chip's title.
import { afterEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter } from "react-router-dom";
import { cleanup, render, within } from "@testing-library/react";

let listRuns: unknown[] = [];
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) =>
        path === "/runs" ? { data: { items: listRuns, page: 1, pageSize: 25, totalItems: listRuns.length, totalPages: 1 } } : { data: {} },
      ),
      POST: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});

import { ExecutionsTab } from "./ExecutionsTab";

afterEach(() => {
  cleanup();
  listRuns = [];
});

const RUN = { traceId: "0198aaaa-bbbb-cccc-dddd-eeeeffff0009", jobName: "deploy", type: "bash", status: "queued", manual: true, triggeredBy: "alice@example.com" };

const renderTab = () =>
  within(
    render(
      <MemoryRouter>
        <ExecutionsTab />
      </MemoryRouter>,
    ).container,
  );

describe("History — a run started during a freeze", () => {
  it("marks the row, naming who, why and which", async () => {
    listRuns = [
      {
        ...RUN,
        freezeOverride: {
          by: "alice@example.com", reason: "incident 42", at: "2026-12-10T10:00:00Z", relation: "member",
          freezes: [{ kind: "installation", setAt: "2026-12-01T00:00:00Z", reason: "year-end" }],
        },
      },
    ];
    const chip = await renderTab().findByText("During a freeze");
    expect(chip.getAttribute("title")).toBe("Started during the installation freeze (year-end) by alice@example.com: incident 42");
  });

  it("does not mark an ordinary run", async () => {
    listRuns = [RUN];
    const q = renderTab();
    await q.findByText("deploy");
    expect(q.queryByText("During a freeze")).toBeNull();
  });
});
