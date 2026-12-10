// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// 2.5.8 SC-18, "Answers" row 28: the installation's switch for SSH
// certificates, on General, says it stops all signing.

const { GET, PUT } = vi.hoisted(() => ({ GET: vi.fn(), PUT: vi.fn(async (..._a: unknown[]) => ({ data: {}, error: undefined })) }));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET, PUT } as unknown as typeof actual.api };
});

import { GeneralSection } from "./General";

afterEach(() => {
  cleanup();
  GET.mockReset();
  PUT.mockClear();
});

describe("GeneralSection", () => {
  it("turns SSH certificates on, and says off stops all signing", async () => {
    GET.mockResolvedValue({ data: { appName: "C", timezone: "UTC", maxConcurrent: 4, sshCertificatesEnabled: false } });
    render(<GeneralSection canWrite />);
    const box = (await screen.findByLabelText("Allow SSH certificates")) as HTMLInputElement;
    expect(box.checked).toBe(false);
    expect(screen.getByText(/Off stops all signing/)).toBeTruthy();
    expect(screen.getByText(/nothing falls back to a key/)).toBeTruthy();
    fireEvent.click(box);
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    await waitFor(() => expect(PUT).toHaveBeenCalled());
    const [path, init] = PUT.mock.calls[0] as unknown as [string, { body: { sshCertificatesEnabled?: boolean } }];
    expect(path).toBe("/settings/general");
    expect(init.body.sshCertificatesEnabled).toBe(true);
  });

  it("says how many waiting setup runs turning certificates off cancelled (Answers row 32)", async () => {
    GET.mockResolvedValue({ data: { appName: "C", timezone: "UTC", maxConcurrent: 4, sshCertificatesEnabled: true } });
    PUT.mockResolvedValueOnce({ data: { sshCertificatesEnabled: false, cancelledSetupRuns: 2 } as object, error: undefined });
    render(<GeneralSection canWrite />);
    const box = (await screen.findByLabelText("Allow SSH certificates")) as HTMLInputElement;
    expect(screen.getByText(/cancels the scopes' setup runs still waiting/)).toBeTruthy();
    fireEvent.click(box);
    fireEvent.click(screen.getByRole("button", { name: "Save Changes" }));
    expect(await screen.findByText(/2 setup runs waiting to log in with a certificate were cancelled/)).toBeTruthy();
  });
});
