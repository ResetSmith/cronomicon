// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// A scope's SSH certificates (2.5.8 SC6b): the readiness table with its notes,
// the break-glass key, the setup runs (and when they are not offered), Retire's
// ticked list and confirmation, and the switch both ways.

const { GET, POST, PUT } = vi.hoisted(() => ({
  GET: vi.fn(),
  POST: vi.fn(async (..._a: unknown[]) => ({ data: { traceId: "t-1", hosts: ["web01"], skipped: [] } as unknown, error: undefined as unknown })),
  PUT: vi.fn(async (..._a: unknown[]) => ({ data: {} as unknown, error: undefined as unknown })),
}));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET, POST, PUT } as unknown as typeof actual.api };
});

import { ScopeCertificatesField, setupAgents } from "./ScopeCertificates";
import type { components } from "../../api/schema";

type Runner = components["schemas"]["Runner"];

const agent = { id: "r1", name: "r1", kind: "agent", ownerAgency: "ag:FIN", inventory: "cronomicon", capabilities: ["bash", "ansible"] } as Runner;
const bg = { publicKey: "ssh-ed25519 AAAAbg", fingerprint: "SHA256:bg", recordedBy: "alice", recordedAt: "t" };

function scope(over: Record<string, unknown> = {}) {
  return { id: "sc-web", scope: "web", name: "web", sshAuth: "key" as "key" | "certificate", agencies: [{ id: "ag:FIN", name: "Finance" }], boundRunners: [], ...over };
}

function serve(readiness: object, runners: Runner[] = [agent], issuers: object[] = [{ slot: "active", issuer: "builtin", caId: "ca1" }]) {
  GET.mockImplementation(async (path: string) => {
    if (path === "/scopes/{scopeId}/certificate-readiness") return { data: readiness };
    if (path === "/agencies/{agencyId}/ssh-ca") return { data: { issuers, cas: [] } };
    if (path === "/runners") return { data: runners };
    if (path === "/ssh/credentials")
      return {
        data: [
          { id: "k1", label: "deploy_key", publicKey: "ssh-ed25519 AAAAk1", fingerprint: "SHA256:k1", ownerAgency: "ag:FIN" },
          { id: "k2", label: "break_glass_copy", publicKey: "ssh-ed25519 AAAAbg", fingerprint: "SHA256:bg", ownerAgency: "ag:FIN" },
          { id: "k3", label: "no_public", ownerAgency: "ag:FIN" },
        ],
      };
    return { data: undefined };
  });
}

function renderField(s = scope(), canEdit = true) {
  return render(
    <MemoryRouter>
      <ScopeCertificatesField scope={s} canEdit={canEdit} onChanged={() => {}} />
    </MemoryRouter>,
  );
}

afterEach(() => {
  cleanup();
  GET.mockReset();
  POST.mockClear();
  PUT.mockClear();
});

describe("ScopeCertificatesField", () => {
  it("shows a reader without configureApp the choice alone", () => {
    renderField(scope({ sshAuth: "certificate" }), false);
    expect(screen.getByText(/each run logs in with a certificate/)).toBeTruthy();
    expect(GET).not.toHaveBeenCalled();
  });

  it("shows each host's state and notes, the binary KRL as something to act on", async () => {
    serve({
      sshAuth: "key",
      slot: "active",
      caFingerprint: "SHA256:ca",
      caAlgorithm: "ed25519",
      allReady: false,
      breakGlass: bg,
      hosts: [
        {
          host: "web01",
          state: "does_not_trust",
          fips: false,
          breakGlass: "present",
          notes: [
            { subject: "revoked_keys_binary", state: "present", detail: "/etc/ssh/krl, which does not revoke SHA256:x" },
            { subject: "refused:app", state: "refused", detail: "unsafe_path: /opt/app" },
          ],
        },
        { host: "web02", state: "fips_ed25519", fips: true, retiredPresent: ["SHA256:k1"] },
      ],
      retiredKeys: [{ fingerprint: "SHA256:k1", publicKey: "x", credentialLabel: "deploy_key", retiredBy: "alice", retiredAt: "t" }],
    });
    renderField();
    const web01 = await screen.findByTestId("readiness-web01");
    expect(within(web01).getByText("Does not trust the CA yet")).toBeTruthy();
    expect(within(web01).getByText(/binary KRL the setup leaves alone: \/etc\/ssh\/krl, which does not revoke SHA256:x/)).toBeTruthy();
    expect(within(web01).getByText(/Not edited for app: unsafe_path: \/opt\/app/)).toBeTruthy();
    const web02 = screen.getByTestId("readiness-web02");
    expect(within(web02).getByText("In FIPS mode: not ready for an ed25519 CA")).toBeTruthy();
    expect(within(web02).getByText(/A retired key is back: deploy_key/)).toBeTruthy();
    // Not all ready: no switch.
    expect((screen.getByRole("button", { name: "Switch to certificates" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("offers no setup run where no agent may take it, and says why", async () => {
    serve({ sshAuth: "key", slot: "active", caFingerprint: "SHA256:ca", hosts: [{ host: "web01", state: "not_tested" }] }, [
      { ...agent, inventory: "local" } as Runner,
    ]);
    renderField();
    const prepare = (await screen.findByRole("button", { name: "Prepare hosts" })) as HTMLButtonElement;
    await waitFor(() => expect(prepare.disabled).toBe(true));
    expect(screen.getByText(/No agent of the scope's agency that runs Ansible from Cronomicon's inventory/)).toBeTruthy();
  });

  it("starts Prepare hosts on a key scope with a key and a become secret", async () => {
    serve({ sshAuth: "key", slot: "active", caFingerprint: "SHA256:ca", hosts: [{ host: "web01", state: "not_tested" }], breakGlass: bg });
    renderField();
    const prepare = (await screen.findByRole("button", { name: "Prepare hosts" })) as HTMLButtonElement;
    await waitFor(() => expect(prepare.disabled).toBe(false));
    fireEvent.click(prepare);
    fireEvent.change(screen.getByLabelText("Log in as"), { target: { value: "deploy" } });
    const start = screen.getByRole("button", { name: "Start: Prepare hosts" }) as HTMLButtonElement;
    expect(start.disabled).toBe(true); // a key scope connects with a key
    await screen.findByRole("option", { name: "deploy_key" });
    fireEvent.change(screen.getByLabelText("With the key"), { target: { value: "deploy_key" } });
    fireEvent.click(screen.getByLabelText(/The password in a secret/));
    fireEvent.change(screen.getByLabelText("The become password's secret"), { target: { value: "sudo_pw" } });
    fireEvent.click(start);
    await waitFor(() => expect(POST).toHaveBeenCalled());
    const [path, init] = POST.mock.calls[0] as unknown as [string, { body: object }];
    expect(path).toBe("/scopes/{scopeId}/setup-runs");
    expect(init.body).toEqual({ action: "prepare", login: "deploy", sshCredential: "deploy_key", becomeSecret: "sudo_pw" });
    expect(await screen.findByText("Open the run in History")).toBeTruthy();
  });

  it("offers Retire once every host is ready with the break-glass key, lists only keys with a public key and never the break-glass key, and asks to confirm", async () => {
    serve({
      sshAuth: "certificate",
      slot: "active",
      caFingerprint: "SHA256:ca",
      allReady: true,
      breakGlass: bg,
      hosts: [{ host: "web01", state: "ready", breakGlass: "present" }],
    });
    renderField(scope({ sshAuth: "certificate" }));
    const retire = (await screen.findByRole("button", { name: "Retire the static key" })) as HTMLButtonElement;
    await waitFor(() => expect(retire.disabled).toBe(false));
    fireEvent.click(retire);
    fireEvent.change(screen.getByLabelText("Log in as"), { target: { value: "deploy" } });
    expect(screen.queryByLabelText("With the key")).toBeNull(); // a certificate scope connects with a certificate
    const key = await screen.findByLabelText(/deploy_key/);
    expect(screen.queryByLabelText(/break_glass_copy/)).toBeNull();
    expect(screen.queryByLabelText(/no_public/)).toBeNull();
    expect(screen.getByText(/not a complete list of the keys on the hosts/)).toBeTruthy();
    fireEvent.click(key);
    const start = screen.getByRole("button", { name: "Start: Retire the static key" }) as HTMLButtonElement;
    expect(start.disabled).toBe(true);
    fireEvent.click(screen.getByLabelText(/Retired as far as the files show/));
    fireEvent.click(start);
    await waitFor(() => expect(POST).toHaveBeenCalled());
    const [, init] = POST.mock.calls[0] as unknown as [string, { body: object }];
    expect(init.body).toEqual({ action: "retire", login: "deploy", retireKeys: ["deploy_key"] });
  });

  it("holds Retire back until the break-glass key is on every host", async () => {
    serve({ sshAuth: "certificate", slot: "active", caFingerprint: "SHA256:ca", allReady: true, breakGlass: bg, hosts: [{ host: "web01", state: "ready", breakGlass: "absent" }] });
    renderField(scope({ sshAuth: "certificate" }));
    const retire = (await screen.findByRole("button", { name: "Retire the static key" })) as HTMLButtonElement;
    await waitFor(() => expect(runnersLoaded()).toBe(true));
    expect(retire.disabled).toBe(true);
    expect(retire.title).toMatch(/break-glass key must be present on every host/);
  });

  it("records a break-glass key", async () => {
    serve({ sshAuth: "key", slot: "active", caFingerprint: "SHA256:ca", hosts: [] });
    renderField();
    fireEvent.click(await screen.findByRole("button", { name: "Record the break-glass key" }));
    fireEvent.change(screen.getByLabelText("Break-glass public key"), { target: { value: " ssh-ed25519 AAAAnew offline " } });
    fireEvent.click(screen.getByRole("button", { name: "Record the key" }));
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: object }];
    expect(path).toBe("/scopes/{scopeId}/break-glass");
    expect(init.body).toEqual({ publicKey: "ssh-ed25519 AAAAnew offline" });
  });

  it("shows the hosts a refused switch names", async () => {
    serve({ sshAuth: "key", slot: "active", caFingerprint: "SHA256:ca", allReady: true, hosts: [{ host: "web01", state: "ready" }] });
    PUT.mockResolvedValueOnce({
      data: undefined,
      error: { code: "hosts_not_ready", message: "not every host is ready", hosts: [{ host: "web03", state: "unreachable" }] },
    });
    renderField();
    fireEvent.click(await screen.findByRole("button", { name: "Switch to certificates" }));
    const confirms = screen.getAllByRole("button", { name: "Switch to certificates" });
    fireEvent.click(confirms[confirms.length - 1]);
    expect(await screen.findByText("web03: Unreachable")).toBeTruthy();
  });

  it("says switching back clears the retired keys, which Retire revoked", async () => {
    serve({
      sshAuth: "certificate",
      slot: "active",
      caFingerprint: "SHA256:ca",
      hosts: [{ host: "web01", state: "ready" }],
      retiredKeys: [{ fingerprint: "SHA256:k1", publicKey: "x", credentialLabel: "deploy_key", retiredBy: "a", retiredAt: "t" }],
    });
    renderField(scope({ sshAuth: "certificate" }));
    fireEvent.click(await screen.findByRole("button", { name: "Switch back to keys" }));
    expect(screen.getByText(/Retire revoked the keys it removed that nothing else used \(deploy_key\)/)).toBeTruthy();
    const confirms = screen.getAllByRole("button", { name: "Switch back to keys" });
    fireEvent.click(confirms[confirms.length - 1]);
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    expect((PUT.mock.calls[0] as unknown as [string, { body: object }])[1].body).toEqual({ sshAuth: "key" });
  });
});

function runnersLoaded() {
  return GET.mock.calls.some((c) => c[0] === "/runners");
}

describe("setupAgents", () => {
  it("is the route's rule: the scope's agency's agents with Ansible, on Cronomicon's inventory, bound when the scope binds", () => {
    const s = scope();
    expect(setupAgents(s, [agent]).length).toBe(1);
    expect(setupAgents(s, [{ ...agent, inventory: "local" } as Runner]).length).toBe(0);
    expect(setupAgents(s, [{ ...agent, kind: "server" } as Runner]).length).toBe(0);
    expect(setupAgents(s, [{ ...agent, ownerAgency: "ag:TAX" } as Runner]).length).toBe(0);
    expect(setupAgents(s, [{ ...agent, capabilities: ["bash"] } as Runner]).length).toBe(0);
    expect(setupAgents(scope({ boundRunners: [{ runnerId: "r2" }] }), [agent]).length).toBe(0);
    expect(setupAgents(scope({ boundRunners: [{ runnerId: "r1" }] }), [agent]).length).toBe(1);
  });
});
