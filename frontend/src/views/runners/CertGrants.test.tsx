// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// A runner's SSH certificate grants and source addresses (2.5.8 SC6c): the
// list, adding and removing (the revoke said before and after), and the
// addresses, with the warning for a runner that holds grants and has none.

const { GET, PUT } = vi.hoisted(() => ({
  GET: vi.fn(),
  PUT: vi.fn(async (..._a: unknown[]) => ({ data: { revoked: 0 } as unknown, error: undefined as unknown })),
}));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET, PUT } as unknown as typeof actual.api };
});

import { RunnerCertGrantsSection } from "./CertGrants";

function serve(grants: object[], addresses: string[] = []) {
  GET.mockImplementation(async (path: string) => {
    if (path === "/runners/{id}/cert-grants") return { data: { runnerId: "r1", grants, certSourceAddresses: addresses } };
    if (path === "/scopes")
      return {
        data: [
          { id: "sc-web", scope: "web", source: "git", name: "web.yml", agencies: [{ id: "ag:FIN", name: "Finance" }] },
          { id: "sc-tax", name: "tax", agencies: [{ id: "ag:TAX", name: "Tax" }] },
        ],
      };
    return { data: undefined };
  });
}

afterEach(() => {
  cleanup();
  GET.mockReset();
  PUT.mockClear();
});

describe("RunnerCertGrantsSection", () => {
  it("is not shown for the local runner, a runner of the built-in agency, or without configureApp", () => {
    const { rerender } = render(<RunnerCertGrantsSection runnerId="r1" kind="server" ownerAgencyId="ag:FIN" canConfig />);
    expect(screen.queryByText("SSH certificate grants")).toBeNull();
    rerender(<RunnerCertGrantsSection runnerId="r1" kind="agent" ownerAgencyId="global" canConfig />);
    expect(screen.queryByText("SSH certificate grants")).toBeNull();
    rerender(<RunnerCertGrantsSection runnerId="r1" kind="agent" ownerAgencyId="ag:FIN" canConfig={false} />);
    expect(screen.queryByText("SSH certificate grants")).toBeNull();
    expect(GET).not.toHaveBeenCalled();
  });

  it("lists the grants, adds one on a scope of the runner's agency, says a removal revokes, and saves the whole list", async () => {
    serve([
      { scopeId: "", scopeName: "", principal: "deploy" },
      { scopeId: "sc-gone", scopeName: "old", scopeGone: true, principal: "ops" },
    ]);
    PUT.mockResolvedValueOnce({ data: { revoked: 2 }, error: undefined });
    render(<RunnerCertGrantsSection runnerId="r1" kind="agent" ownerAgencyId="ag:FIN" canConfig />);
    expect(await screen.findByText(/on every scope of the agency/)).toBeTruthy();
    expect(screen.getByText(/the scope is gone: this grants nothing/)).toBeTruthy();
    // Only the runner's own agency's scopes are offered.
    await screen.findByRole("option", { name: "web" });
    expect(screen.queryByRole("option", { name: "tax" })).toBeNull();
    fireEvent.change(screen.getByLabelText("Grant on scope"), { target: { value: "sc-web" } });
    fireEvent.change(screen.getByLabelText("Grant for login"), { target: { value: "app" } });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    fireEvent.click(screen.getByRole("button", { name: "Remove ops on old" }));
    expect(screen.getByText(/Saving removes 1 grant, and revokes/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save grants" }));
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: object }];
    expect(path).toBe("/runners/{id}/cert-grants");
    expect(init.body).toEqual({
      grants: [
        { scopeId: "", principal: "deploy" },
        { scopeId: "sc-web", principal: "app" },
      ],
    });
    expect(await screen.findByText(/2 unexpired certificates the removed grants covered were revoked/)).toBeTruthy();
  });

  it("warns that a runner with grants and no source addresses is certified for anywhere, and saves addresses", async () => {
    serve([{ scopeId: "", principal: "deploy" }]);
    render(<RunnerCertGrantsSection runnerId="r1" kind="agent" ownerAgencyId="ag:FIN" canConfig />);
    expect(await screen.findByText(/holds grants and has no source addresses/)).toBeTruthy();
    fireEvent.change(screen.getByLabelText("Certificate source addresses"), { target: { value: "203.0.113.7\n10.20.0.0/16" } });
    fireEvent.click(screen.getByRole("button", { name: "Save addresses" }));
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: object }];
    expect(path).toBe("/runners/{id}/cert-source-addresses");
    expect(init.body).toEqual({ addresses: ["203.0.113.7", "10.20.0.0/16"] });
  });
});

// The review of SC6, finding 7: saving the addresses keeps grants added and
// not yet saved, and the reverse.
describe("RunnerCertGrantsSection — each half keeps its own edits", () => {
  it("keeps an unsaved grant when the addresses are saved", async () => {
    let addresses: string[] = [];
    GET.mockImplementation(async (path: string) => {
      if (path === "/runners/{id}/cert-grants") return { data: { runnerId: "r1", grants: [], certSourceAddresses: addresses } };
      if (path === "/scopes") return { data: [] };
      return { data: undefined };
    });
    PUT.mockImplementation(async (...args: unknown[]) => {
      const [path, init] = args as [string, unknown];
      if (path === "/runners/{id}/cert-source-addresses") addresses = (init as { body: { addresses: string[] } }).body.addresses;
      return { data: {}, error: undefined };
    });
    render(<RunnerCertGrantsSection runnerId="r1" kind="agent" ownerAgencyId="ag:FIN" canConfig />);
    // No grant yet: compact, and opened by a click.
    fireEvent.click(await screen.findByRole("button", { name: /^SSH certificates/ }));
    fireEvent.change(await screen.findByLabelText("Grant for login"), { target: { value: "deploy" } });
    fireEvent.click(screen.getByRole("button", { name: "Add" }));
    fireEvent.change(screen.getByLabelText("Certificate source addresses"), { target: { value: "203.0.113.7" } });
    fireEvent.click(screen.getByRole("button", { name: "Save addresses" }));
    await waitFor(() => expect(GET.mock.calls.filter((c) => c[0] === "/runners/{id}/cert-grants").length).toBeGreaterThan(1));
    expect(screen.getByText(/on every scope of the agency/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Save grants" }) as HTMLButtonElement).disabled).toBe(false);
  });
});

// 2.5.9 FOa (SC7f's review, carried): a stored list that does not parse is
// said to be unreadable, not shown as "none", and the repair names at least
// one address: an untouched Save would sign from anywhere.
describe("RunnerCertGrantsSection — unreadable source addresses", () => {
  it("says the list cannot be read and saves only a list with an address", async () => {
    GET.mockImplementation(async (path: string) => {
      if (path === "/runners/{id}/cert-grants")
        return { data: { runnerId: "r1", grants: [{ scopeId: "", principal: "deploy" }], certSourceAddresses: [], certSourceAddressesUnreadable: true } };
      if (path === "/scopes") return { data: [] };
      return { data: undefined };
    });
    render(<RunnerCertGrantsSection runnerId="r1" kind="agent" ownerAgencyId="ag:FIN" canConfig />);
    expect(await screen.findByText(/stored source addresses cannot be read/)).toBeTruthy();
    expect(screen.queryByText(/good from anywhere/)).toBeNull();
    const save = screen.getByRole("button", { name: "Save addresses" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Certificate source addresses"), { target: { value: "10.20.0.0/16" } });
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    expect((PUT.mock.calls[0] as unknown as [string, { body: object }])[1].body).toEqual({ addresses: ["10.20.0.0/16"] });
  });
});

describe("RunnerCertGrantsSection — folded (2.7.0)", () => {
  it("names a grant for a scope that is gone in the folded heading", async () => {
    const { resetSectionChoicesForTests } = await import("../../components/sectionChoices");
    localStorage.clear();
    resetSectionChoicesForTests();
    serve([{ scopeId: "sc-gone", scopeName: "old", scopeGone: true, principal: "ops" }]);
    render(<RunnerCertGrantsSection runnerId="r1" kind="agent" ownerAgencyId="ag:FIN" canConfig />);
    await screen.findByText(/the scope is gone: this grants nothing/);
    fireEvent.click(screen.getByRole("button", { name: "SSH certificates" }));
    expect(screen.getByText("⚠ 1 grant for a scope that is gone")).toBeTruthy();
    localStorage.clear();
    resetSectionChoicesForTests();
  });
});
