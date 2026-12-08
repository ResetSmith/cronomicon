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
const caps = vi.hoisted(() => ({ manageEnvVars: true }));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET, POST, PUT } as unknown as typeof actual.api, fetchCapabilities: vi.fn(async () => caps) };
});

import { ScopeCertificatesField, setupAgents } from "./ScopeCertificates";
import type { components } from "../../api/schema";

type Runner = components["schemas"]["Runner"];

// The server's shapes (the review of SC6, findings 1 and 2): a runner's owner
// is {id, name}; an SSH key's owner is the agency's NAME.
const agent: Runner = { id: "r1", name: "r1", kind: "agent", ownerAgency: { id: "ag:FIN", name: "Finance" }, inventory: "cronomicon", capabilities: ["bash", "ansible"] };
const bg = { publicKey: "ssh-ed25519 AAAAbg", fingerprint: "SHA256:bg", recordedBy: "alice", recordedAt: "t" };

function scope(over: Record<string, unknown> = {}) {
  return { id: "sc-web", scope: "web", name: "web", sshAuth: "key" as "key" | "certificate", agencies: [{ id: "ag:FIN", name: "Finance" }], boundRunners: [], ...over };
}

function serve(
  readiness: object,
  runners: Runner[] = [agent],
  issuers: object[] = [{ slot: "active", issuer: "builtin", caId: "ca1" }],
  nextReadiness?: object,
  cas: object[] = [{ id: "ca1", state: "active" }],
) {
  GET.mockImplementation(async (path: string, init?: { params?: { query?: { slot?: string } } }) => {
    if (path === "/scopes/{scopeId}/certificate-readiness") return { data: init?.params?.query?.slot === "next" ? nextReadiness : readiness };
    if (path === "/agencies/{agencyId}/ssh-ca") return { data: { issuers, cas } };
    if (path === "/runners") return { data: runners };
    if (path === "/ssh/credentials")
      return {
        data: [
          { id: "k1", label: "deploy_key", publicKey: "ssh-ed25519 AAAAk1", fingerprint: "SHA256:k1", ownerAgency: "Finance" },
          { id: "k2", label: "break_glass_copy", publicKey: "ssh-ed25519 AAAAbg", fingerprint: "SHA256:bg", ownerAgency: "Finance" },
          { id: "k3", label: "no_public", ownerAgency: "Finance" },
          { id: "k4", label: "tax_key", publicKey: "ssh-ed25519 AAAAk4", fingerprint: "SHA256:k4", ownerAgency: "Tax" },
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
  caps.manageEnvVars = true;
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
      { ...agent, inventory: "local" },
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
    // Another agency's key is not offered.
    expect(screen.queryByRole("option", { name: "tax_key" })).toBeNull();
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
    expect(screen.queryByLabelText(/tax_key/)).toBeNull();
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
      retiredKeys: [
        { fingerprint: "SHA256:k1", publicKey: "x", credentialLabel: "deploy_key", retiredBy: "a", retiredAt: "t", revoked: true },
        { fingerprint: "SHA256:k9", publicKey: "y", credentialLabel: "shared_key", retiredBy: "a", retiredAt: "t", revoked: false },
      ],
    });
    renderField(scope({ sshAuth: "certificate" }));
    // The panel tells revoked from kept.
    expect(await screen.findByText(/deploy_key .*revoked: closed to every runner/)).toBeTruthy();
    expect(screen.getByText(/shared_key .*kept: still used elsewhere/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Switch back to keys" }));
    // Only the revoked key is named as revoked.
    expect(screen.getByText(/Retire revoked deploy_key \(nothing else used it\)/)).toBeTruthy();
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
    expect(setupAgents(s, [{ ...agent, inventory: "local" }]).length).toBe(0);
    expect(setupAgents(s, [{ ...agent, kind: "server" }]).length).toBe(0);
    expect(setupAgents(s, [{ ...agent, ownerAgency: { id: "ag:TAX", name: "Tax" } }]).length).toBe(0);
    expect(setupAgents(s, [{ ...agent, capabilities: ["bash"] }]).length).toBe(0);
    expect(setupAgents(scope({ boundRunners: [{ runnerId: "r2" }] }), [agent]).length).toBe(0);
    expect(setupAgents(scope({ boundRunners: [{ runnerId: "r1" }] }), [agent]).length).toBe(1);
  });
});

describe("ScopeCertificatesField — the review of SC6", () => {
  // Finding 4: the switch and Retire are judged on the ACTIVE CA, whichever
  // CA the table shows.
  it("keeps the switch closed while only the next CA's hosts are ready", async () => {
    serve(
      { sshAuth: "key", slot: "active", caFingerprint: "SHA256:ca", allReady: false, breakGlass: bg, hosts: [{ host: "web01", state: "does_not_trust", breakGlass: "present" }] },
      [agent],
      [
        { slot: "active", issuer: "builtin", caId: "ca1" },
        { slot: "next", issuer: "builtin", caId: "ca2" },
      ],
      { sshAuth: "key", slot: "next", caFingerprint: "SHA256:next", allReady: true, breakGlass: bg, hosts: [{ host: "web01", state: "ready", breakGlass: "present" }] },
    );
    renderField();
    fireEvent.change(await screen.findByLabelText("Readiness for which CA"), { target: { value: "next" } });
    expect(await screen.findByText("Ready")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Switch to certificates" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByText(/Every host is ready for the active CA/)).toBeNull();
  });

  // Finding 8: with no active issuer the route takes only a keyed Prepare or
  // break-glass run while the agency has CAs; a key and a become secret need
  // Manage Env Vars.
  it("offers only what the route takes with no active issuer", async () => {
    serve({ sshAuth: "key", slot: "active", hosts: [] }, [agent], [], undefined, []);
    renderField();
    const prepare = (await screen.findByRole("button", { name: "Prepare hosts" })) as HTMLButtonElement;
    await waitFor(() => expect(prepare.title).toMatch(/no SSH certificate issuer/));
    expect(prepare.disabled).toBe(true);
    cleanup();
    serve({ sshAuth: "key", slot: "active", hosts: [] }, [agent], [], undefined, [{ id: "ca1", state: "retired", keyWipedAt: "t" }]);
    renderField();
    const again = (await screen.findByRole("button", { name: "Prepare hosts" })) as HTMLButtonElement;
    await waitFor(() => expect(again.disabled).toBe(false));
  });

  it("refuses a keyed run to someone without Manage Env Vars, saying why", async () => {
    caps.manageEnvVars = false;
    serve({ sshAuth: "key", slot: "active", caFingerprint: "SHA256:ca", hosts: [{ host: "web01", state: "not_tested" }] });
    renderField();
    const prepare = (await screen.findByRole("button", { name: "Prepare hosts" })) as HTMLButtonElement;
    await waitFor(() => expect(prepare.disabled).toBe(false));
    fireEvent.click(prepare);
    fireEvent.change(screen.getByLabelText("Log in as"), { target: { value: "deploy" } });
    const start = screen.getByRole("button", { name: "Start: Prepare hosts" }) as HTMLButtonElement;
    await waitFor(() => expect(start.title).toMatch(/Manage Env Vars/));
    expect(start.disabled).toBe(true);
    expect((screen.getByLabelText("With the key") as HTMLSelectElement).disabled).toBe(true);
  });
});

// SC7f (found writing the manual): the readiness test was API only; the
// panel asks an agent with the feature to test the hosts with the CA shown.
describe("ScopeCertificatesField — testing the hosts", () => {
  it("asks an agent with the ssh-certificates feature to test the scope's hosts", async () => {
    const certAgent: Runner = { ...agent, id: "r2", name: "agent-cert", features: ["test-connection", "ssh-certificates"] };
    serve({ sshAuth: "key", slot: "active", caFingerprint: "SHA256:ca", hosts: [{ host: "web01", state: "not_tested" }] }, [agent, certAgent]);
    POST.mockResolvedValueOnce({ data: { id: "t-1" }, error: undefined });
    renderField();
    fireEvent.click(await screen.findByRole("button", { name: "Test the hosts…" }));
    const select = (await screen.findByLabelText("The agent to test with")) as HTMLSelectElement;
    // Only the agent with the feature is offered.
    expect([...select.options].map((o) => o.value)).toEqual(["", "r2"]);
    fireEvent.change(select, { target: { value: "r2" } });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    await waitFor(() => expect(POST).toHaveBeenCalled());
    const [path, init] = POST.mock.calls[0] as unknown as [string, { params: { path: { runnerId: string } }; body: object }];
    expect(path).toBe("/runners/{runnerId}/connection-tests");
    expect(init.params.path.runnerId).toBe("r2");
    expect(init.body).toEqual({ auth: "certificate", scope: "web", slot: "active" });
    expect(await screen.findByText(/press Refresh once it has answered/)).toBeTruthy();
  });
});

// SC7e: a retired CA's line stays on the hosts until removed, which Retire
// does not do: the panel names the hosts that still trust one and offers the
// separate action.
describe("ScopeCertificatesField — removing retired CAs", () => {
  it("names the hosts still trusting a retired CA and starts the removal as a Prepare hosts run", async () => {
    GET.mockImplementation(async (path: string, init?: { params?: { query?: { slot?: string } } }) => {
      if (path === "/scopes/{scopeId}/certificate-readiness")
        return init?.params?.query?.slot === "next"
          ? { data: undefined }
          : {
              data: {
                sshAuth: "certificate",
                slot: "active",
                caFingerprint: "SHA256:new",
                hosts: [
                  { host: "web01", state: "ready", notes: [{ subject: "ca_lines", state: "written", detail: "SHA256:new,SHA256:leaked" }] },
                  { host: "web02", state: "ready", notes: [{ subject: "ca_lines", state: "written", detail: "SHA256:new" }] },
                ],
              },
            };
      if (path === "/agencies/{agencyId}/ssh-ca")
        return { data: { issuers: [{ slot: "active", issuer: "builtin", caId: "ca2" }], cas: [{ id: "ca2", state: "active" }], wipedFingerprints: ["SHA256:leaked"] } };
      if (path === "/runners") return { data: [agent] };
      if (path === "/ssh/credentials") return { data: [] };
      return { data: undefined };
    });
    renderField(scope({ sshAuth: "certificate" }));
    expect(await screen.findByText(/These hosts still trust a CA the agency retired: web01 \(SHA256:leaked\)\./)).toBeTruthy();
    const remove = screen.getByRole("button", { name: "Remove retired CAs from the hosts" }) as HTMLButtonElement;
    await waitFor(() => expect(remove.disabled).toBe(false));
    fireEvent.click(remove);
    expect(screen.getByText(/Retire does not do this: it removes static keys only/)).toBeTruthy();
    fireEvent.change(screen.getByLabelText("Log in as"), { target: { value: "deploy" } });
    fireEvent.click(screen.getByRole("button", { name: "Start: Remove retired CAs from the hosts" }));
    await waitFor(() => expect(POST).toHaveBeenCalled());
    expect((POST.mock.calls[0] as unknown as [string, { body: { action: string } }])[1].body.action).toBe("prepare");
  });

  it("says nothing when every host's record shows the retired CA gone", async () => {
    serve(
      { sshAuth: "certificate", slot: "active", caFingerprint: "SHA256:new", hosts: [{ host: "web01", state: "ready", notes: [{ subject: "ca_lines", state: "written", detail: "SHA256:new" }] }] },
      [agent],
    );
    renderField(scope({ sshAuth: "certificate" }));
    await screen.findByTestId("readiness-web01");
    expect(screen.queryByRole("button", { name: "Remove retired CAs from the hosts" })).toBeNull();
  });
});
