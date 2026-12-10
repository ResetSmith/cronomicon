// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

// 2.5.8 SC6d: a run's detail shows the SSH certificates it was issued, and a
// scope's setup run says what it did and where its findings are.

let RUN: Record<string, unknown> = {};
const { GET } = vi.hoisted(() => ({ GET: vi.fn() }));
vi.mock("../../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../api/client")>();
  return { ...actual, api: { GET } as unknown as typeof actual.api };
});

import { RunDetail } from "./ExecutionsTab";

beforeEach(() => {
  GET.mockReset();
  GET.mockImplementation(async (path: string) => (path === "/runs/{traceId}" ? { data: RUN } : { data: "" }));
});
afterEach(cleanup);

describe("the run detail's SSH certificates and setup run", () => {
  it("lists the certificates, a renewal and a revoke", async () => {
    RUN = {
      traceId: "t-1",
      jobName: "deploy",
      status: "success",
      sshCertificates: [
        { at: "2026-12-08T10:00:00Z", purpose: "run", issuer: "builtin", caFingerprint: "SHA256:ca", serial: "123", keyId: "crn:t-1:r1:u",
          principals: ["deploy"], sourceAddresses: ["10.0.0.0/8"], validAfter: "2026-12-08T09:59:30Z", validBefore: "2026-12-08T11:00:00Z" },
        { at: "2026-12-08T10:50:00Z", purpose: "renewal", issuer: "builtin", caFingerprint: "SHA256:ca", serial: "456", keyId: "crn:t-1:r1:u",
          principals: ["deploy"], sourceAddresses: [], validAfter: "2026-12-08T10:49:30Z", validBefore: "2026-12-08T11:50:00Z",
          revokedAt: "2026-12-08T11:00:00Z", revokedBy: "alice" },
      ],
    };
    render(<MemoryRouter><RunDetail traceId="t-1" /></MemoryRouter>);
    expect(await screen.findByText("SSH certificates")).toBeTruthy();
    expect(screen.getByText("123")).toBeTruthy();
    expect(screen.getByText(/from 10\.0\.0\.0\/8/)).toBeTruthy();
    expect(screen.getByText(/Renewal/)).toBeTruthy();
    expect(screen.getByText(/revoked .*\(alice\)/)).toBeTruthy();
  });

  it("says what a setup run did, with no job", async () => {
    RUN = { traceId: "t-2", jobName: "cronomicon:setup:retire", setupAction: "retire", scope: "web", status: "success" };
    render(<MemoryRouter><RunDetail traceId="t-2" /></MemoryRouter>);
    expect(await screen.findByText(/Retire the static key on scope web/)).toBeTruthy();
    expect(screen.getByRole("link", { name: "Scopes" }).getAttribute("href")).toBe("/scopes");
    expect(screen.queryByRole("link", { name: "Open job" })).toBeNull();
    expect(screen.queryByText("SSH certificates")).toBeNull();
  });
});
