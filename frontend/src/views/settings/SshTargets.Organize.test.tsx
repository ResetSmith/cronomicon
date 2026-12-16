// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// SSH Targets' registry, organized (ST-O, 2026-12-15;
// `.aidata/20261215-ssh-targets-organize.md`): a View of List or By scope (By
// scope the default, remembered), the status tiles as filters counted over the
// other filters, OS / Key / Origin filters, a wider search, and sections per
// scope that open collapsed past 25 records, each linking to its scope.

type Host = Record<string, unknown>;
let HOSTS: Host[] = [];
const SCOPES = [
  { id: "sc-web", scope: "prod-web" },
  { id: "sc-db", scope: "Prod-db" },
];
const CREDS = [{ id: "k-dep", label: "deploy_key", ownerAgency: "Finance" }];

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string) => {
        if (path === "/ssh/hosts") return { data: HOSTS };
        if (path === "/ssh/credentials") return { data: CREDS };
        if (path === "/scopes") return { data: SCOPES };
        if (path === "/agencies") return { data: [{ id: "global", name: "Global" }, { id: "ag-fin", name: "Finance" }] };
        return { data: [] };
      }),
      POST: vi.fn(async () => ({ data: {} })),
      PUT: vi.fn(async () => ({ data: {} })),
      DELETE: vi.fn(async () => ({ data: {} })),
    } as unknown as typeof actual.api,
  };
});
vi.mock("../../agency", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../agency")>();
  return { ...actual, useAgencyOptional: () => null };
});
vi.mock("../../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/access")>();
  return { ...actual, useMyAccess: () => null };
});

import { SSH_TARGETS_VIEW_KEY, SshTargetsSection } from "./SshTargets";

const h = (id: string, over: Host = {}): Host => ({
  id,
  hostname: id,
  address: `10.0.0.${id.length}`,
  port: 22,
  os: "Linux",
  user: "deploy",
  source: "cronomicon",
  status: "verified",
  scopeId: null,
  ownerAgency: "ag-fin",
  ownerAgencyName: "Finance",
  canEdit: true,
  canDelete: true,
  ...over,
});
const FEW = () => [
  h("web-01", { scopeId: "sc-web", authKeyEnvVar: "WEB_KEY" }),
  h("web-02", { scopeId: "sc-web", status: "conn_error", authKeyEnvVar: "WEB_KEY" }),
  h("db-01", { scopeId: "sc-db", os: "Windows", user: "sqladmin" }),
  h("old-01", { scopeId: "sc-gone" }),
  h("bastion-x", { authCredentialId: "k-dep", status: "cred_error" }),
];

beforeEach(() => {
  HOSTS = FEW();
  localStorage.clear();
});
afterEach(cleanup);

const open = async () => {
  render(
    <MemoryRouter>
      <SshTargetsSection canWrite />
    </MemoryRouter>,
  );
  await waitFor(() => expect(screen.getAllByRole("button", { name: /Total/ }).length).toBe(1));
  await waitFor(() => expect(screen.getByRole("table")).toBeTruthy());
};
// A section's toggle is the expandable button in the table's body (Columns has one too, above it).
const sectionButtons = () => Array.from(document.querySelectorAll<HTMLButtonElement>("table tbody button[aria-expanded]"));
const sectionTitles = () => sectionButtons().map((b) => b.textContent?.replace(/^[▼▶]/, ""));
const shown = (name: string) => screen.queryByText(name) !== null;
const tile = (name: RegExp) => screen.getByRole("button", { name }) as HTMLButtonElement;
const select = (label: string, value: string) => fireEvent.change(screen.getByRole("combobox", { name: label }), { target: { value } });

describe("SSH Targets — By scope", () => {
  it("is the default: a section per scope by name, then Other scopes, then Written by hand", async () => {
    await open();
    await waitFor(() => expect(sectionTitles()).toEqual(["Prod-db", "prod-web", "Other scopes", "Written by hand"]));
    // Five records, so every section is open.
    for (const n of ["web-01", "web-02", "db-01", "old-01", "bastion-x"]) expect(shown(n), n).toBe(true);
    // A section counts its records and its errors.
    const web = screen.getByRole("button", { name: "prod-web" }).closest("td") as HTMLElement;
    expect(web.textContent).toMatch(/2 hosts/);
    expect(web.textContent).toMatch(/1 with errors/);
    // A scope's section links to it; Other scopes and Written by hand do not.
    expect(within(web).getByRole("link", { name: "Open scope" }).getAttribute("href")).toBe("/scopes?scope=sc-web");
    expect(screen.getAllByRole("link", { name: "Open scope" })).toHaveLength(2);
  });

  it("collapses and expands a section, and Expand all / Collapse all reach every one", async () => {
    await open();
    await waitFor(() => expect(shown("web-01")).toBe(true));
    fireEvent.click(screen.getByRole("button", { name: "prod-web" }));
    expect(shown("web-01")).toBe(false);
    expect(shown("db-01")).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Collapse all" }));
    for (const n of ["web-01", "db-01", "bastion-x"]) expect(shown(n), n).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Expand all" }));
    for (const n of ["web-01", "db-01", "bastion-x"]) expect(shown(n), n).toBe(true);
  });

  it("opens collapsed past 25 records shown (the owner, Q3), and expanded again when a filter brings it under", async () => {
    HOSTS = Array.from({ length: 26 }, (_, i) => h(`node-${String(i).padStart(2, "0")}`, { scopeId: i % 2 ? "sc-web" : "sc-db", os: i === 0 ? "Windows" : "Linux" }));
    await open();
    await waitFor(() => expect(sectionTitles()).toEqual(["Prod-db", "prod-web"]));
    expect(shown("node-00")).toBe(false);
    select("OS", "Windows");
    await waitFor(() => expect(shown("node-00")).toBe(true));
  });

  it("is remembered when the person picks List, and List has no sections", async () => {
    await open();
    fireEvent.click(screen.getByRole("button", { name: "List" }));
    expect(localStorage.getItem(SSH_TARGETS_VIEW_KEY)).toBe("list");
    expect(sectionButtons()).toHaveLength(0);
    cleanup();
    await open();
    expect((screen.getByRole("button", { name: "List" }) as HTMLButtonElement).getAttribute("aria-pressed")).toBe("true");
    expect(sectionButtons()).toHaveLength(0);
    expect(shown("bastion-x")).toBe(true);
  });

  it("opens a record's edit row inside its section", async () => {
    await open();
    const row = screen.getByText("db-01").closest("tr") as HTMLElement;
    fireEvent.click(within(row).getByRole("button", { name: "Edit" }));
    await waitFor(() => expect(screen.getByPlaceholderText("IP or FQDN")).toBeTruthy());
    // The edit row sits in db-01's section, under its row.
    expect(screen.getByPlaceholderText("IP or FQDN").closest("tbody")).toBe(row.closest("tbody"));
  });
});

describe("SSH Targets — the tiles filter by status", () => {
  it("shows one status, counts over the other filters, and a second click or Total shows every status", async () => {
    await open();
    expect(tile(/^Errors 2$/).getAttribute("aria-pressed")).toBe("false");
    fireEvent.click(tile(/^Errors 2$/));
    expect(tile(/^Errors 2$/).getAttribute("aria-pressed")).toBe("true");
    expect(shown("web-02")).toBe(true);
    expect(shown("bastion-x")).toBe(true);
    expect(shown("web-01")).toBe(false);
    // Another filter narrows the counts too: one error is imported.
    select("Origin", "imported");
    await waitFor(() => expect(tile(/^Errors 1$/)).toBeTruthy());
    expect(tile(/^Total 4/)).toBeTruthy();
    fireEvent.click(tile(/^Errors 1$/));
    expect(shown("web-01")).toBe(true);
    fireEvent.click(tile(/^Verified/));
    fireEvent.click(tile(/^Total/));
    expect(shown("web-02")).toBe(true);
  });
});

describe("SSH Targets — the filters", () => {
  it("filters by OS, key and origin", async () => {
    await open();
    select("OS", "Windows");
    expect(shown("db-01")).toBe(true);
    expect(shown("web-01")).toBe(false);
    select("OS", "");
    select("Key", "WEB_KEY");
    expect(shown("web-01") && shown("web-02")).toBe(true);
    expect(shown("bastion-x")).toBe(false);
    select("Key", "deploy_key");
    expect(shown("bastion-x")).toBe(true);
    expect(shown("web-01")).toBe(false);
    select("Key", "__no_key__");
    expect(shown("db-01") && shown("old-01")).toBe(true);
    expect(shown("bastion-x")).toBe(false);
    select("Key", "");
    select("Origin", "hand");
    expect(shown("bastion-x")).toBe(true);
    expect(shown("db-01")).toBe(false);
  });

  it("searches the user and the scope's name, and Clear filters shows everything again", async () => {
    await open();
    fireEvent.change(screen.getByRole("textbox", { name: "Search hosts" }), { target: { value: "sqladmin" } });
    expect(shown("db-01")).toBe(true);
    expect(shown("web-01")).toBe(false);
    fireEvent.change(screen.getByRole("textbox", { name: "Search hosts" }), { target: { value: "PROD-WEB" } });
    expect(shown("web-01")).toBe(true);
    expect(shown("db-01")).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(shown("db-01") && shown("bastion-x")).toBe(true);
    expect((screen.getByRole("textbox", { name: "Search hosts" }) as HTMLInputElement).value).toBe("");
  });

  it("says when nothing matches, and offers to clear", async () => {
    await open();
    fireEvent.change(screen.getByRole("textbox", { name: "Search hosts" }), { target: { value: "nothing-like-this" } });
    expect(screen.getByText("No hosts match the filters.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Clear filters to see all 5" }));
    expect(shown("web-01")).toBe(true);
  });
});
