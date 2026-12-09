// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// "Refuse runners without memory-backed storage" (2.5.7 RK-10): the agency's
// switch, said with the installation's override, and the override itself.

const { GET, PUT } = vi.hoisted(() => ({ GET: vi.fn(), PUT: vi.fn(async () => ({ data: {} })) }));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET, PUT } as unknown as typeof actual.api };
});
vi.mock("../../agency", () => ({ useAgencyOptional: () => ({ agency: "ag:FIN", agencyName: "Finance", onOverview: false }) }));
vi.mock("../../api/access", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/access")>();
  return { ...actual, useMyAccess: () => null };
});

import { InstallationRunnerStorageSection, RunnerStorageSection } from "./RunnerStorage";

afterEach(() => {
  cleanup();
  GET.mockReset();
  PUT.mockClear();
});

describe("RunnerStorageSection", () => {
  it("sets the agency's switch and says when the installation refuses anyway", async () => {
    GET.mockResolvedValue({ data: { refuseDiskStorage: false, installationRefuses: true, effective: true } });
    render(<RunnerStorageSection isGlobal />);
    const box = (await screen.findByLabelText(/Refuse runners without memory-backed storage for Finance's runs/)) as HTMLInputElement;
    expect(screen.getByText(/refuses such runners for every agency/)).toBeTruthy();
    expect(screen.getByText(/does not cover files Ansible, Terraform or the job write/)).toBeTruthy();
    fireEvent.click(box);
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { params: { path: { agencyId: string } }; body: object }];
    expect(path).toBe("/agencies/{agencyId}/runner-storage");
    expect(init.params.path.agencyId).toBe("ag:FIN");
    expect(init.body).toEqual({ refuseDiskStorage: true });
  });
});

describe("InstallationRunnerStorageSection", () => {
  it("is a global administrator's, and sets the override", async () => {
    GET.mockResolvedValue({ data: { refuseDiskStorage: false } });
    const { rerender } = render(<InstallationRunnerStorageSection canWrite={false} />);
    const box = (await screen.findByLabelText(/for every agency/)) as HTMLInputElement;
    expect(box.disabled).toBe(true);
    rerender(<InstallationRunnerStorageSection canWrite />);
    fireEvent.click(screen.getByLabelText(/for every agency/));
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: object }];
    expect(path).toBe("/settings/runner-storage");
    expect(init.body).toEqual({ refuseDiskStorage: true });
  });
});
