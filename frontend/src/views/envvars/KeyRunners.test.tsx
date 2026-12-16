// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// Keys by runner on the SSH Keys tab (2.5.7 RK6): the Runners cell, assigning
// (with the one-way confirmation), revoking (with what it cannot do), the
// connection test, and the create form's runners.

const RUNNERS = [
  { id: "rn-1", name: "fin-1", kind: "agent", ownerAgency: { id: "ag:FIN", name: "Finance" } },
  { id: "rn-2", name: "fin-2", kind: "agent", ownerAgency: { id: "ag:FIN", name: "Finance" } },
  { id: "rn-t", name: "tax-1", kind: "agent", ownerAgency: { id: "ag:TAX", name: "Tax" } },
  { id: "rn-local", name: "local", kind: "server", ownerAgency: { id: "ag:FIN", name: "Finance" } },
];

const { GET, PUT, POST } = vi.hoisted(() => ({
  GET: vi.fn(),
  PUT: vi.fn(async () => ({ data: {} })),
  POST: vi.fn(),
}));

vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET, PUT, POST } as unknown as typeof actual.api };
});

import { AssignKeyRunnersDialog, ConnectionTestDialog, KeyRunnersCell, KeyRunnersPanel, NewKeyRunnersPicker, RevokeKeyDialog, pickerRunners } from "./KeyRunners";

const cred = (over: object) => ({ id: "k-1", label: "deploy", ownerAgency: "Finance", ...over }) as never;

beforeEach(() => {
  GET.mockImplementation(async (path: string) => {
    if (path === "/runners") return { data: { items: RUNNERS } };
    return { data: {} };
  });
});
afterEach(() => {
  cleanup();
  GET.mockReset();
  PUT.mockClear();
  POST.mockReset();
});

describe("KeyRunnersCell", () => {
  it("says which runners a key reaches", () => {
    const { rerender } = render(<KeyRunnersCell cred={cred({ runnerRestricted: false, runners: [] })} />);
    expect(screen.getByText("Unrestricted")).toBeTruthy();
    rerender(<KeyRunnersCell cred={cred({ runnerRestricted: true, runners: [] })} />);
    expect(screen.getByText("Restricted · none").getAttribute("title")).toMatch(/assigned to no runner/);
    rerender(<KeyRunnersCell cred={cred({ runnerRestricted: true, runners: ["fin-1", "fin-2", "fin-3 (gone)"] })} />);
    expect(screen.getByText("Restricted").getAttribute("title")).toBe("Restricted to fin-1, fin-2, fin-3 (gone)");
  });
});

describe("AssignKeyRunnersDialog", () => {
  it("offers the key's agency's runners, and confirms before restricting a key for good", async () => {
    const onSaved = vi.fn();
    render(<AssignKeyRunnersDialog cred={cred({ runnerRestricted: false })} current={[]} onClose={() => {}} onSaved={onSaved} />);
    fireEvent.click(await screen.findByLabelText("Assign fin-1"));
    expect(screen.queryByLabelText("Assign tax-1")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    // Not yet: the confirmation names who loses the key and that it is one-way.
    expect(PUT).not.toHaveBeenCalled();
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toMatch(/restricts deploy for good/);
    expect(alert.textContent).toMatch(/fin-2, local.*lose it/);
    fireEvent.click(screen.getByRole("button", { name: "Restrict the key" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: { runnerIds: string[] } }];
    expect(path).toBe("/ssh/credentials/{credentialId}/runners");
    expect(init.body.runnerIds).toEqual(["rn-1"]);
  });

  it("keeps a gone runner's assignment unless it is unticked, and sends each runner once", async () => {
    const current = [{ runnerId: "rn-old", runnerName: "fin-old", gone: true }, { runnerId: "rn-1", runnerName: "fin-1" }];
    // Opened to add one runner: the gone runner's row (Restore placement's) survives the save.
    const onSaved = vi.fn();
    render(<AssignKeyRunnersDialog cred={cred({ runnerRestricted: true })} current={current} onClose={() => {}} onSaved={onSaved} />);
    fireEvent.click(await screen.findByLabelText("Assign fin-2"));
    expect((screen.getByLabelText("Keep fin-old, which has gone") as HTMLInputElement).checked).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    let [, init] = PUT.mock.calls[0] as unknown as [string, { body: { runnerIds: string[] } }];
    expect([...init.body.runnerIds].sort()).toEqual(["rn-1", "rn-2", "rn-old"]);
    cleanup();

    // Unticked, it goes.
    const onSaved2 = vi.fn();
    render(<AssignKeyRunnersDialog cred={cred({ runnerRestricted: true })} current={current} onClose={() => {}} onSaved={onSaved2} />);
    fireEvent.click(await screen.findByLabelText("Keep fin-old, which has gone"));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSaved2).toHaveBeenCalled());
    [, init] = PUT.mock.calls[1] as unknown as [string, { body: { runnerIds: string[] } }];
    expect(init.body.runnerIds).toEqual(["rn-1"]);
  });
});

describe("RevokeKeyDialog", () => {
  it("revokes, stops runs only when asked, and says what it could not do", async () => {
    POST.mockResolvedValue({
      data: {
        label: "deploy",
        wasRestricted: true,
        removed: [{ runnerName: "fin-1" }],
        runsInFlight: [{ traceId: "tr-1", jobName: "nightly", runnerName: "fin-1", stopped: true }],
        publicKey: "ssh-ed25519 AAAA deploy",
        usedInScopes: ["fin-hosts"],
        note: "No runner is handed this key any more. A revoke cannot take back a copy …",
      },
    });
    const onRevoked = vi.fn();
    render(
      <MemoryRouter>
        <RevokeKeyDialog cred={cred({})} onClose={() => {}} onRevoked={onRevoked} />
      </MemoryRouter>,
    );
    expect(screen.getByText(/does not remove the public key from any host/)).toBeTruthy();
    fireEvent.click(screen.getByLabelText(/Also stop the runs/));
    fireEvent.click(screen.getByRole("button", { name: "Revoke" }));
    expect(await screen.findByText("deploy revoked")).toBeTruthy();
    const [path, init] = POST.mock.calls[0] as unknown as [string, { body: { stopRuns: boolean } }];
    expect(path).toBe("/ssh/credentials/{credentialId}/revoke");
    expect(init.body.stopRuns).toBe(true);
    expect(screen.getByText(/it was assigned to fin-1/)).toBeTruthy();
    expect(screen.getByText(/— stopped/)).toBeTruthy();
    expect(screen.getByText("ssh-ed25519 AAAA deploy")).toBeTruthy();
    expect(screen.getByText(/Scopes fin-hosts/)).toBeTruthy();
    // The scope list is the key's recorded uses, never every host it is on.
    expect(screen.getByText("This is not every host the key is on.")).toBeTruthy();
    expect(screen.getByText(/Used in \(not a complete list\)/)).toBeTruthy();
  });
});

describe("ConnectionTestDialog", () => {
  it("asks for a test and reads it until it ends", async () => {
    POST.mockResolvedValue({ data: { id: "t-1", status: "queued" } });
    let reads = 0;
    GET.mockImplementation(async (path: string) => {
      if (path === "/runners/{runnerId}/connection-tests/{testId}") {
        reads++;
        return { data: reads < 2 ? { id: "t-1", status: "handed" } : { id: "t-1", status: "auth_refused", detail: "unable to authenticate" } };
      }
      return { data: {} };
    });
    render(<ConnectionTestDialog runner={{ id: "rn-1", name: "fin-1" }} keys={[{ id: "k-1", label: "deploy" }]} onClose={() => {}} pollMs={5} />);
    fireEvent.change(screen.getByLabelText("Host"), { target: { value: "web01" } });
    fireEvent.change(screen.getByLabelText("Scope (optional)"), { target: { value: "fin-hosts" } });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText("auth refused")).toBeTruthy();
    expect(screen.getByText(/not in the account's authorized_keys/)).toBeTruthy();
    expect(screen.getByText("unable to authenticate")).toBeTruthy();
    const [path, init] = POST.mock.calls[0] as unknown as [string, { params: { path: { runnerId: string } }; body: object }];
    expect(path).toBe("/runners/{runnerId}/connection-tests");
    expect(init.params.path.runnerId).toBe("rn-1");
    expect(init.body).toEqual({ credentialId: "k-1", host: "web01", scope: "fin-hosts" });
    expect(screen.getByRole("button", { name: "Test again" })).toBeTruthy();
  });

  it("says what the server refused", async () => {
    POST.mockResolvedValue({ error: { code: "key_not_assigned", message: "the SSH key \"deploy\" is not assigned to runner fin-1" } });
    render(<ConnectionTestDialog runner={{ id: "rn-1", name: "fin-1" }} keys={[{ id: "k-1", label: "deploy" }]} onClose={() => {}} />);
    fireEvent.change(screen.getByLabelText("Host"), { target: { value: "web01" } });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText(/not assigned to runner fin-1/)).toBeTruthy();
  });
});

describe("NewKeyRunnersPicker", () => {
  it("offers the creating agency's runners and says a key with none reaches none", async () => {
    const onChange = vi.fn();
    render(<NewKeyRunnersPicker agencyName="Finance" picked={[]} onChange={onChange} />);
    fireEvent.click(await screen.findByLabelText("Hand it to fin-2"));
    expect(onChange).toHaveBeenCalledWith(["rn-2"]);
    expect(screen.queryByLabelText("Hand it to tax-1")).toBeNull();
    expect(screen.getByText(/with none picked, no runner is handed it/)).toBeTruthy();
  });
});

describe("after a revoke (RK-14)", () => {
  const answer = { label: "deploy", wasRestricted: true, removed: [], runsInFlight: [], usedInScopes: [], note: "n" };

  it("offers to replace a stored key", async () => {
    POST.mockResolvedValue({ data: answer });
    const onReplace = vi.fn();
    const onRevoked = vi.fn();
    render(
      <MemoryRouter>
        <RevokeKeyDialog cred={cred({ source: "stored" })} onClose={() => {}} onRevoked={onRevoked} onReplace={onReplace} />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Revoke" }));
    fireEvent.click(await screen.findByRole("button", { name: "Replace the key…" }));
    expect(onRevoked).toHaveBeenCalled();
    expect(onReplace).toHaveBeenCalled();
  });

  it("points an external key to its agency's store", async () => {
    POST.mockResolvedValue({ data: answer });
    render(
      <MemoryRouter>
        <RevokeKeyDialog cred={cred({ source: "vault" })} onClose={() => {}} onRevoked={() => {}} onReplace={() => {}} />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Revoke" }));
    expect(await screen.findByText(/read from its agency's secret store: replace it there/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Replace the key…" })).toBeNull();
  });
});

describe("the key's runners panel", () => {
  it("offers a connection test on an agent, not on the local runner", async () => {
    GET.mockImplementation(async (path: string) => {
      if (path === "/runners") return { data: { items: RUNNERS } };
      if (path === "/ssh/credentials/{credentialId}/runners")
        return {
          data: {
            restricted: true,
            canAssign: true,
            runners: [
              { runnerId: "rn-1", runnerName: "fin-1" },
              { runnerId: "rn-local", runnerName: "local" },
            ],
          },
        };
      return { data: {} };
    });
    render(
      <MemoryRouter>
        <KeyRunnersPanel cred={cred({ runnerRestricted: true })} onChanged={() => {}} />
      </MemoryRouter>,
    );
    expect(await screen.findByRole("button", { name: "Test a connection from fin-1 with deploy" })).toBeTruthy();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Test a connection from local with deploy" })).toBeNull());
  });
});

describe("the connection test, when reading stops", () => {
  it("says so and lets the person test again", async () => {
    POST.mockResolvedValue({ data: { id: "t-1", status: "queued" } });
    GET.mockImplementation(async (path: string) => {
      if (path === "/runners/{runnerId}/connection-tests/{testId}") return { error: { message: "server unavailable" } };
      return { data: {} };
    });
    render(<ConnectionTestDialog runner={{ id: "rn-1", name: "fin-1" }} keys={[{ id: "k-1", label: "deploy" }]} onClose={() => {}} pollMs={5} />);
    fireEvent.change(screen.getByLabelText("Host"), { target: { value: "web01" } });
    fireEvent.click(screen.getByRole("button", { name: "Test" }));
    expect(await screen.findByText(/Could not read the test: server unavailable/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Test again" }) as HTMLButtonElement).disabled).toBe(false);
  });
});

describe("the create form's runners, when the agency changes", () => {
  it("clears the picks", async () => {
    const onChange = vi.fn();
    const { rerender } = render(<NewKeyRunnersPicker agencyName="Finance" picked={["rn-1"]} onChange={onChange} />);
    await screen.findByLabelText("Hand it to fin-1");
    expect(onChange).not.toHaveBeenCalled();
    rerender(<NewKeyRunnersPicker agencyName="Tax" picked={["rn-1"]} onChange={onChange} />);
    expect(onChange).toHaveBeenCalledWith([]);
  });
});

// Found on the dev stack (2026-12-13): a host whose agent was re-enrolled
// leaves offline rows under its name, and a picker of names alone offered
// eleven identical rows, one of them live.
describe("a picker's runners that share a name", () => {
  const SAME = [
    { id: "0190-aaaa-old111", name: "web-1", kind: "agent", status: "offline", lastHeartbeatAt: "2026-12-01T10:00:00Z", ownerAgency: { id: "ag:FIN", name: "Finance" } },
    { id: "0190-bbbb-live22", name: "web-1", kind: "agent", status: "online", lastHeartbeatAt: "2026-12-13T10:00:00Z", ownerAgency: { id: "ag:FIN", name: "Finance" } },
    { id: "0190-cccc-old333", name: "web-1", kind: "agent", status: "offline", lastHeartbeatAt: "2026-12-05T10:00:00Z", ownerAgency: { id: "ag:FIN", name: "Finance" } },
    { id: "rn-db", name: "db-1", kind: "agent", status: "offline", ownerAgency: { id: "ag:FIN", name: "Finance" } },
  ];

  it("puts the live one first, says when the others were last seen, and tells them apart by id", () => {
    const got = pickerRunners(SAME as never);
    expect(got.map((p) => p.label)).toEqual(["web-1 (…live22)", "web-1 (…old333)", "web-1 (…old111)", "db-1"]);
    expect(got[0].state).toBe("online");
    expect(got[1].state).toMatch(/^offline · last seen /);
    expect(got[3].state).toBe("offline · last seen never");
  });

  it("names each in the dialogs, so the one ticked is the one meant", async () => {
    GET.mockImplementation(async (path: string) => (path === "/runners" ? { data: { items: SAME } } : { data: {} }));
    const onSaved = vi.fn();
    render(<AssignKeyRunnersDialog cred={cred({ runnerRestricted: true })} current={[]} onClose={() => {}} onSaved={onSaved} />);
    fireEvent.click(await screen.findByLabelText("Assign web-1 (…live22)"));
    expect(screen.getAllByText(/^offline · last seen/).length).toBe(3);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const [, init] = PUT.mock.calls[0] as unknown as [string, { body: { runnerIds: string[] } }];
    expect(init.body.runnerIds).toEqual(["0190-bbbb-live22"]);
    cleanup();

    const onChange = vi.fn();
    render(<NewKeyRunnersPicker agencyName="Finance" picked={[]} onChange={onChange} />);
    fireEvent.click(await screen.findByLabelText("Hand it to web-1 (…live22)"));
    expect(onChange).toHaveBeenCalledWith(["0190-bbbb-live22"]);
  });
});
