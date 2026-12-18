// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";

// Settings → SSH certificates (2.5.8 SC6a): the issuers, the custody
// acknowledgement, Test signing and its two confirmations, the maximum
// validity with and without an issuer, rotation, and the emergency
// retirement's confirmation ("Answers" rows 20, 28 and 29).

const { GET, POST, PUT, DELETE } = vi.hoisted(() => ({
  GET: vi.fn(),
  POST: vi.fn(async (..._a: unknown[]) => ({ data: {} as unknown, error: undefined as unknown })),
  PUT: vi.fn(async (..._a: unknown[]) => ({ data: {} as unknown, error: undefined as unknown })),
  DELETE: vi.fn(async (..._a: unknown[]) => ({ data: {}, error: undefined })),
}));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET, POST, PUT, DELETE } as unknown as typeof actual.api };
});
const agencyCtx = vi.hoisted(() => ({ agency: "ag:FIN", agencyName: "Finance" }));
vi.mock("../../agency", () => ({ useAgencyOptional: () => ({ ...agencyCtx, onOverview: false }) }));
vi.mock("../../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/access")>();
  return { ...actual, useMyAccess: () => null };
});

import { SshCertificatesSection, fmtValidity } from "./SshCertificates";
import { resetSectionChoicesForTests } from "../../components/sectionChoices";

const ed = { id: "ca1", issuer: "builtin", state: "active", algorithm: "ed25519", fingerprint: "SHA256:active" };
const nxt = { id: "ca2", issuer: "builtin", state: "next", algorithm: "ecdsa-p256", fingerprint: "SHA256:next" };

function state(over: Record<string, unknown> = {}) {
  return {
    agencyId: "ag:FIN",
    enabled: true,
    backupsEncrypted: false,
    ownHashicorpStore: true,
    maxValidityBoundsSec: [300, 86400],
    builtinAlgorithms: ["ed25519", "ecdsa-p256", "rsa-3072", "rsa-4096"],
    issuers: [],
    cas: [],
    nextIssuerMaxValiditySeconds: 7200,
    ...over,
  };
}

function serve(st: object, scopes: object[] = []) {
  GET.mockImplementation(async (path: string) => {
    if (path === "/agencies/{agencyId}/ssh-ca") return { data: st };
    if (path === "/scopes") return { data: scopes };
    return { data: "" };
  });
}

afterEach(() => {
  cleanup();
  localStorage.clear();
  resetSectionChoicesForTests();
  GET.mockReset();
  POST.mockClear();
  PUT.mockClear();
  DELETE.mockClear();
  agencyCtx.agency = "ag:FIN";
  agencyCtx.agencyName = "Finance";
});

describe("SshCertificatesSection", () => {
  it("says the built-in agency has none", async () => {
    agencyCtx.agency = "global";
    render(<SshCertificatesSection isGlobal />);
    expect(screen.getByText(/the built-in administration agency runs nothing/)).toBeTruthy();
    expect(GET).not.toHaveBeenCalled();
  });

  it("says when the installation has certificates off, and offers no first issuer then", async () => {
    serve(state({ enabled: false, ownHashicorpStore: false, backupsEncrypted: true }));
    render(<SshCertificatesSection isGlobal />);
    expect(await screen.findByText(/SSH certificates are off for this installation: nothing is signed/)).toBeTruthy();
    // The review of SC6, finding 8: the server refuses a first issuer then (409).
    const make = screen.getByRole("button", { name: "Make the CA" }) as HTMLButtonElement;
    expect(make.disabled).toBe(true);
    expect(make.title).toMatch(/a global administrator turns them on in Settings → General/);
  });

  it("asks for the custody acknowledgement before making a CA while backups are not encrypted", async () => {
    serve(state({ ownHashicorpStore: false }));
    render(<SshCertificatesSection isGlobal />);
    const make = await screen.findByRole("button", { name: "Make the CA" });
    expect((make as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByLabelText(/a backup and the KEK together sign as Finance/));
    fireEvent.change(screen.getByLabelText("Algorithm"), { target: { value: "ecdsa-p256" } });
    expect(screen.getByText(/for hosts in FIPS mode and for old targets/)).toBeTruthy();
    fireEvent.click(make);
    await waitFor(() => expect(POST).toHaveBeenCalled());
    const [path, init] = POST.mock.calls[0] as unknown as [string, { body: object }];
    expect(path).toBe("/agencies/{agencyId}/ssh-ca/builtin");
    expect(init.body).toEqual({ slot: "active", algorithm: "ecdsa-p256", acknowledgeCustody: true });
  });

  it("recommends the agency's own store and describes RSA as a policy's choice", async () => {
    serve(state({ backupsEncrypted: true }));
    render(<SshCertificatesSection isGlobal />);
    fireEvent.click(await screen.findByLabelText("A CA Cronomicon keeps"));
    expect(screen.getByText(/keeps the key out of Cronomicon altogether, which is recommended/)).toBeTruthy();
    fireEvent.change(screen.getByLabelText("Algorithm"), { target: { value: "rsa-3072" } });
    expect(screen.getByText(/for a policy that requires RSA. It reaches no host that ed25519 or ECDSA does not/)).toBeTruthy();
    expect(screen.queryByLabelText(/I understand/)).toBeNull();
  });

  it("runs Test signing, asks to confirm a wiped CA, and saves with the confirmation", async () => {
    serve(state());
    POST.mockResolvedValueOnce({
      data: { ok: true, findings: [], fingerprint: "SHA256:store", algorithm: "ecdsa-p256", perRunKey: "ecdsa-p256", reinstatesWipedCA: true },
      error: undefined,
    });
    render(<SshCertificatesSection isGlobal />);
    fireEvent.change(await screen.findByLabelText("Mount"), { target: { value: "ssh-fin" } });
    fireEvent.change(screen.getByLabelText("Role"), { target: { value: "cronomicon" } });
    fireEvent.change(screen.getByLabelText("Login to test with"), { target: { value: "deploy" } });
    fireEvent.click(screen.getByRole("button", { name: "Test signing" }));
    expect(await screen.findByText("Test signing passed.")).toBeTruthy();
    const save = screen.getByRole("button", { name: "Save the issuer" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.click(screen.getByLabelText(/make a new CA in the store instead/));
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: object }];
    expect(path).toBe("/agencies/{agencyId}/ssh-ca/store");
    expect(init.body).toEqual({ slot: "active", mount: "ssh-fin", role: "cronomicon", principal: "deploy", reinstateWipedCA: true });
  });

  it("shows Test signing's findings when the save is refused", async () => {
    serve(state());
    POST.mockResolvedValueOnce({ data: { ok: true, findings: [] }, error: undefined });
    PUT.mockResolvedValueOnce({
      data: undefined,
      error: { code: "issuer_test_failed", message: "Test signing did not pass", findings: ["The role's max_ttl is below the maximum."] },
    });
    render(<SshCertificatesSection isGlobal />);
    fireEvent.change(await screen.findByLabelText("Mount"), { target: { value: "ssh-fin" } });
    fireEvent.change(screen.getByLabelText("Role"), { target: { value: "r" } });
    fireEvent.change(screen.getByLabelText("Login to test with"), { target: { value: "deploy" } });
    fireEvent.click(screen.getByRole("button", { name: "Test signing" }));
    fireEvent.click(await screen.findByRole("button", { name: "Save the issuer" }));
    expect(await screen.findByText("The role's max_ttl is below the maximum.")).toBeTruthy();
  });

  it("sets the maximum the next issuer starts from when there is none", async () => {
    serve(state());
    render(<SshCertificatesSection isGlobal />);
    expect(await screen.findByText(/2 hours for the agency's next issuer/)).toBeTruthy();
    fireEvent.change(screen.getByLabelText(/Minutes/), { target: { value: "30" } });
    fireEvent.click(screen.getByRole("button", { name: "Save the maximum" }));
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: object }];
    expect(path).toBe("/agencies/{agencyId}/ssh-ca/max-validity");
    expect(init.body).toEqual({ seconds: 1800 });
  });

  it("warns that a Cronomicon-managed next CA is no standby, and blocks retiring the active CA until the switch", async () => {
    serve(
      state({
        backupsEncrypted: true,
        maxValiditySeconds: 3600,
        nextIssuerMaxValiditySeconds: undefined,
        issuers: [
          { slot: "active", issuer: "builtin", caId: "ca1" },
          { slot: "next", issuer: "builtin", caId: "ca2" },
        ],
        cas: [ed, nxt],
      }),
    );
    render(<SshCertificatesSection isGlobal />);
    expect(await screen.findByText(/switch to the next CA first, then retire this one/)).toBeTruthy();
    expect(screen.getByText(/A Cronomicon-managed next CA is stored beside the active one/)).toBeTruthy();
    const row = screen.getByTestId("ca-SHA256:active");
    const retire = within(row).getByRole("button", { name: "Retire in an emergency" }) as HTMLButtonElement;
    expect(retire.disabled).toBe(true);
    // Drop says a dropped CA stays trusted until it is wiped (finding 9).
    fireEvent.click(screen.getByRole("button", { name: "Drop the next CA" }));
    expect(screen.getByText(/hosts keep trusting its line, and setup runs keep writing it, until it is wiped/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Switch to the next CA" }));
    fireEvent.click(screen.getByRole("button", { name: "Switch" }));
    await waitFor(() => expect(POST).toHaveBeenCalled());
    expect(POST.mock.calls[0][0]).toBe("/agencies/{agencyId}/ssh-ca/switch");
  });

  // 2.7.0 (item 2): the three rotation writes the screen's regrouping moves,
  // pinned against the screen as it was: Switch, Drop and Return.
  it("sends Switch, Drop and Return to their routes for the agency in use", async () => {
    const both = state({
      backupsEncrypted: true,
      maxValiditySeconds: 3600,
      nextIssuerMaxValiditySeconds: undefined,
      issuers: [
        { slot: "active", issuer: "builtin", caId: "ca1" },
        { slot: "next", issuer: "builtin", caId: "ca2" },
      ],
      cas: [ed, nxt],
    });
    serve(both);
    render(<SshCertificatesSection isGlobal />);
    fireEvent.click(await screen.findByRole("button", { name: "Switch to the next CA" }));
    fireEvent.click(screen.getByRole("button", { name: "Switch" }));
    await waitFor(() => expect(POST).toHaveBeenCalledTimes(1));
    expect(POST.mock.calls[0][0]).toBe("/agencies/{agencyId}/ssh-ca/switch");
    expect((POST.mock.calls[0][1] as { params: { path: unknown } }).params.path).toEqual({ agencyId: "ag:FIN" });
    fireEvent.click(await screen.findByRole("button", { name: "Drop the next CA" }));
    fireEvent.click(screen.getByRole("button", { name: "Drop" }));
    await waitFor(() => expect(DELETE).toHaveBeenCalledTimes(1));
    expect(DELETE.mock.calls[0][0]).toBe("/agencies/{agencyId}/ssh-ca/next");
    expect((DELETE.mock.calls[0][1] as { params: { path: unknown } }).params.path).toEqual({ agencyId: "ag:FIN" });
    cleanup();

    const retired = { id: "ca0", issuer: "builtin", state: "retired", algorithm: "ed25519", fingerprint: "SHA256:old" };
    serve(state({ backupsEncrypted: true, maxValiditySeconds: 3600, issuers: [{ slot: "active", issuer: "builtin", caId: "ca1" }], cas: [ed, retired] }));
    render(<SshCertificatesSection isGlobal />);
    const row = await screen.findByTestId("ca-SHA256:old");
    fireEvent.click(within(row).getByRole("button", { name: "Return" }));
    await waitFor(() => expect(POST).toHaveBeenCalledTimes(2));
    expect(POST.mock.calls[1][0]).toBe("/agencies/{agencyId}/ssh-ca/cas/{caId}/return");
    expect((POST.mock.calls[1][1] as { params: { path: unknown } }).params.path).toEqual({ agencyId: "ag:FIN", caId: "ca0" });
  });

  it("names the certificate scopes an emergency retirement of the only CA cuts off, and asks to confirm", async () => {
    serve(
      state({
        backupsEncrypted: true,
        maxValiditySeconds: 3600,
        issuers: [{ slot: "active", issuer: "builtin", caId: "ca1" }],
        cas: [ed],
      }),
      [
        { scope: "web", source: "git", name: "web.yml", sshAuth: "certificate", agencies: [{ id: "ag:FIN", name: "Finance" }] },
        { scope: "db", sshAuth: "key", agencies: [{ id: "ag:FIN", name: "Finance" }] },
        // Another agency's certificate scope is not this CA's to cut off.
        { scope: "tax-web", sshAuth: "certificate", agencies: [{ id: "ag:TAX", name: "Tax" }] },
      ],
    );
    render(<SshCertificatesSection isGlobal />);
    fireEvent.click(await screen.findByRole("button", { name: "Retire in an emergency" }));
    expect(await screen.findByText(/lose their way to their hosts: web\./)).toBeTruthy();
    expect(screen.getByText(/run the published playbook by hand with the break-glass key/)).toBeTruthy();
    const go = screen.getByRole("button", { name: "Retire it now" }) as HTMLButtonElement;
    expect(go.disabled).toBe(true);
    fireEvent.click(screen.getByLabelText(/cannot come back/));
    fireEvent.click(go);
    await waitFor(() => expect(POST).toHaveBeenCalled());
    const [path, init] = POST.mock.calls[0] as unknown as [string, { params: { path: { caId: string } }; body: object }];
    expect(path).toBe("/agencies/{agencyId}/ssh-ca/cas/{caId}/emergency-retire");
    expect(init.params.path.caId).toBe("ca1");
    expect(init.body).toEqual({ confirm: true });
    // SC7e: the removal from the hosts is a separate step, said after.
    expect(await screen.findByText(/Hosts still trust its line until it is removed/)).toBeTruthy();
  });

  it("says a store CA need not be retired for a leak through Cronomicon", async () => {
    serve(
      state({
        maxValiditySeconds: 3600,
        issuers: [{ slot: "active", issuer: "hashicorp", caId: "ca1", settings: { mount: "ssh-fin", role: "r" } }],
        cas: [{ ...ed, issuer: "hashicorp" }],
      }),
    );
    render(<SshCertificatesSection isGlobal />);
    fireEvent.click(await screen.findByRole("button", { name: "Retire in an emergency" }));
    expect(await screen.findByText(/rotating the agency's store credential ends what the leak gave/)).toBeTruthy();
  });

  it("shows the trusted CA file with the order rule", async () => {
    const st = state({ backupsEncrypted: true, maxValiditySeconds: 3600, issuers: [{ slot: "active", issuer: "builtin", caId: "ca1" }], cas: [ed] });
    GET.mockImplementation(async (path: string) => {
      if (path === "/agencies/{agencyId}/ssh-ca") return { data: st };
      if (path === "/agencies/{agencyId}/ssh-ca/trusted-user-ca-keys") return { data: "ecdsa-sha2-nistp256 AAAA cronomicon:ag:FIN:SHA256:x\n" };
      return { data: [] };
    });
    render(<SshCertificatesSection isGlobal />);
    fireEvent.click(await screen.findByRole("button", { name: /Files for the hosts/ }));
    fireEvent.click(await screen.findByRole("button", { name: "Show the trusted CA file" }));
    expect(await screen.findByText(/cronomicon:ag:FIN:SHA256:x/)).toBeTruthy();
    expect(screen.getAllByText(/a host in FIPS mode should get no ed25519 line at all/).length).toBeGreaterThan(0);
  });
});

describe("SshCertificatesSection's layout (2.7.0)", () => {
  it("shows three cards to an agency that never had a CA", async () => {
    serve(state({ backupsEncrypted: true }));
    render(<SshCertificatesSection isGlobal />);
    expect(await screen.findByText("Issuers")).toBeTruthy();
    expect(screen.getByText("Maximum validity")).toBeTruthy();
    expect(screen.queryByText("CA keys")).toBeNull();
    expect(screen.queryByRole("button", { name: /Files for the hosts/ })).toBeNull();
    expect(screen.queryByText("Rotation")).toBeNull();
  });

  it("keeps CA keys and the files after an emergency retirement left no issuer", async () => {
    const gone = { id: "ca1", issuer: "builtin", state: "retired", algorithm: "ed25519", fingerprint: "SHA256:gone", keyWipedAt: "t" };
    serve(state({ backupsEncrypted: true, cas: [gone] }));
    render(<SshCertificatesSection isGlobal />);
    expect(await screen.findByText("CA keys")).toBeTruthy();
    expect(screen.getByTestId("ca-SHA256:gone")).toBeTruthy();
    expect(screen.getByRole("button", { name: /Files for the hosts/ })).toBeTruthy();
  });

  it("puts rotation in the Next slot, and keeps the files fold's choice", async () => {
    serve(state({ backupsEncrypted: true, maxValiditySeconds: 3600, issuers: [{ slot: "active", issuer: "builtin", caId: "ca1" }], cas: [ed] }));
    const { unmount } = render(<SshCertificatesSection isGlobal />);
    fireEvent.click(await screen.findByRole("button", { name: "Add a next CA…" }));
    expect(screen.getByRole("radiogroup", { name: "The next issuer" })).toBeTruthy();
    expect(screen.queryByText(/A rotation, and a change of issuer, are one procedure/)).toBeNull();
    fireEvent.click(within(screen.getByText("Issuers").parentElement as HTMLElement).getByRole("button", { name: "About this section" }));
    expect(screen.getByText(/A rotation, and a change of issuer, are one procedure/)).toBeTruthy();
    const files = screen.getByRole("button", { name: /Files for the hosts/ });
    expect(files.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(files);
    unmount();
    render(<SshCertificatesSection isGlobal />);
    expect((await screen.findByRole("button", { name: /Files for the hosts/ })).getAttribute("aria-expanded")).toBe("true");
  });
});

describe("fmtValidity", () => {
  it("speaks in hours or minutes", () => {
    expect(fmtValidity(3600)).toBe("1 hour");
    expect(fmtValidity(7200)).toBe("2 hours");
    expect(fmtValidity(1800)).toBe("30 minutes");
  });
});
