// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.6.2 — Settings while working in the administration agency (Central).
//
// An Agency section that can only say "switch to an agency" there is not
// offered: the agency's own secret store, SSH certificates and runner storage
// always; SSH Targets once Central holds no host record; the Recycle Bin once
// it is empty. The section an address names is kept, so a link still lands.
// In any other agency nothing is left out.

type Ctx = { agency: string; agencyName: string; onOverview: boolean; choices: { id: string; name: string; kind: string }[] };
const { inUse } = vi.hoisted(() => ({ inUse: { current: null as null | Ctx } }));
vi.mock("../agency", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../agency")>();
  return { ...actual, useAgencyOptional: () => inUse.current };
});

let NOTICES: { kind: string; subject: string }[] = [];
let BIN: unknown[] = [];
vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    fetchCapabilities: vi.fn(async () => ({
      vault: false, apprise: false, compose: true, composeAdmin: true, composeUnbound: true, manageRoles: true, manageRolesGlobal: true,
      configureApp: true, configureAppGlobal: true, manageEnvVars: true, triggerJobs: true, killJobs: true, unrestricted: true,
      manageFreezes: true, manageFreezesGlobal: true,
    })),
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/notices") return { data: NOTICES };
        if (path === "/recycle-bin") return { data: { items: BIN, retentionDays: 30 } };
        if (path === "/settings/general") return { data: { appName: "Cronomicon", timezone: "UTC", appTimezone: "UTC", maxConcurrent: 4 } };
        return { data: [] };
      }),
      PUT: vi.fn(async () => ({ data: {} })),
      POST: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});

import { Settings } from "./Settings";

const CHOICES = [
  { id: "global", name: "Central", kind: "agency" },
  { id: "ag-ops", name: "Operations", kind: "agency" },
];
const central: Ctx = { agency: "global", agencyName: "Central", onOverview: false, choices: CHOICES };
const ops: Ctx = { agency: "ag-ops", agencyName: "Operations", onOverview: false, choices: CHOICES };

beforeEach(() => {
  inUse.current = central;
  NOTICES = [];
  BIN = [];
});
afterEach(cleanup);

const open = async (at = "/settings") => {
  render(
    <MemoryRouter initialEntries={[at]}>
      <Settings />
    </MemoryRouter>,
  );
  await waitFor(() => expect(screen.getByText("Agency")).toBeTruthy());
};
// A section's entry in the list on the left (its heading, when open, is a second match).
const entries = (label: string) => [...document.querySelectorAll("[data-section]")].filter((el) => el.textContent === label);
const listed = (label: string) => entries(label).length > 0;
const POINTERS = ["Secret store", "SSH certificates"];

describe("Settings in the administration agency (2.6.2)", () => {
  it("leaves out the sections that only point elsewhere, and SSH Targets and the Recycle Bin once empty", async () => {
    await open();
    await waitFor(() => expect(listed("Recycle Bin")).toBe(false));
    await waitFor(() => expect(listed("SSH Targets")).toBe(false));
    for (const label of POINTERS) expect(listed(label), label).toBe(false);
    // The installation's Runner storage stays; the agency's is the one left out.
    expect(entries("Runner storage")).toHaveLength(1);
    for (const label of ["Users & Access", "Service Accounts", "Repositories", "Alerts", "General", "Freezes"]) expect(listed(label), label).toBe(true);
  });

  it("keeps SSH Targets while the administration still holds host records, and the Recycle Bin while it holds something", async () => {
    NOTICES = [{ kind: "central_holds_work", subject: "central:host" }];
    BIN = [{ kind: "job", name: "old-job" }];
    await open();
    await waitFor(() => expect(listed("SSH Targets")).toBe(true));
    expect(listed("Recycle Bin")).toBe(true);
    for (const label of POINTERS) expect(listed(label), label).toBe(false);
  });

  it("still opens a left-out section its address names", async () => {
    await open("/settings?tab=sshcerts");
    await waitFor(() => expect(listed("SSH certificates")).toBe(true));
    expect(listed("Secret store")).toBe(false);
  });

  it("leaves nothing out in an ordinary agency", async () => {
    inUse.current = ops;
    await open();
    for (const label of [...POINTERS, "SSH Targets", "Recycle Bin"]) expect(listed(label), label).toBe(true);
    expect(entries("Runner storage")).toHaveLength(2);
  });
});
