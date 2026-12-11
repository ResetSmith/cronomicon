// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.5.9 FO-11: a freeze calendar is Manage freezes's and an ordinary one
// compose's, and changing the flag takes both. The editor says so on the
// flag (FX-7), and a holder of Manage freezes alone may create freezes only.

let caps: Record<string, boolean> = {};
let grants: { role: string; agencyId: string; agencyName: string; allScopes: boolean; permissions: string[] }[] = [];
const CALS = [
  { name: "ord", global: false, ownerAgency: "ag-fin", canEdit: true, canDelete: true, canManage: false },
  { name: "fz", global: true, ownerAgency: "ag-fin", canEdit: true, canDelete: true, canManage: true },
];

vi.mock("./calendars", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./calendars")>();
  return { ...actual, useCalendars: () => ({ calendars: CALS, expiryWarningDays: 30, loading: false, error: null }) };
});
vi.mock("../../agency", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../agency")>();
  return { ...actual, useAgencyOptional: () => ({ agency: "ag-fin", agencyName: "FIN" }) };
});
vi.mock("../../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/access")>();
  return {
    ...actual,
    useMyAccess: () => ({ grants }),
    fetchMyAccess: vi.fn(async () => ({ grants })),
  };
});
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    fetchCapabilities: vi.fn(async () => ({ compose: false, manageFreezes: false, ...caps })),
    api: {
      GET: vi.fn(async (path: string, init?: { params?: { path?: { name?: string } } }) => {
        if (path === "/calendars/{name}") {
          const cal = CALS.find((c) => c.name === init?.params?.path?.name);
          return { data: { ...cal, days: [], usedBy: [] } };
        }
        if (path === "/agencies") return { data: [{ id: "ag-fin", name: "FIN" }] };
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});

import { CalendarsTab } from "./CalendarsTab";

afterEach(() => {
  cleanup();
  caps = {};
  grants = [];
});

const open = () =>
  render(
    <MemoryRouter>
      <CalendarsTab />
    </MemoryRouter>,
  );
const freezeBox = () => screen.getByRole("checkbox", { name: /Freeze: forbid its days/ }) as HTMLInputElement;

describe("calendars and Manage freezes (2.5.9 FO-11)", () => {
  it("lets a holder of Manage freezes alone create a freeze, and only a freeze", async () => {
    caps = { manageFreezes: true };
    grants = [{ role: "freezer", agencyId: "ag-fin", agencyName: "FIN", allScopes: false, permissions: ["manageFreezes"] }];
    open();
    fireEvent.click(await screen.findByRole("button", { name: "+ New calendar" }));
    const box = freezeBox();
    expect(box.checked).toBe(true);
    expect(box.disabled).toBe(true);
    expect(screen.getByText(/You may create freeze calendars here/)).toBeTruthy();
  });

  it("does not let a composer make an ordinary calendar a freeze, and says why", async () => {
    caps = { compose: true };
    grants = [{ role: "composer", agencyId: "ag-fin", agencyName: "FIN", allScopes: false, permissions: ["compose"] }];
    open();
    fireEvent.click((await screen.findAllByRole("button", { name: /^Edit/ }))[0]);
    await screen.findByText(/Making a calendar a freeze takes Manage freezes/);
    expect(freezeBox().disabled).toBe(true);
  });

  it("lets someone holding both change the flag", async () => {
    caps = { compose: true, manageFreezes: true };
    grants = [{ role: "admin", agencyId: "ag-fin", agencyName: "FIN", allScopes: false, permissions: ["compose", "manageFreezes"] }];
    CALS[0].canManage = true;
    open();
    fireEvent.click((await screen.findAllByRole("button", { name: /^Edit/ }))[0]);
    await new Promise((r) => setTimeout(r, 20));
    expect(freezeBox().disabled).toBe(false);
    CALS[0].canManage = false;
  });
});
