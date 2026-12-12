// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// Download files (2.6.0, question 278): the button asks the definition's own
// download route, saves what comes back, and says why when nothing does.
const gets: { path: string; id: unknown }[] = [];
let answer: { data?: Blob; error?: { code: string; message: string } } = {};

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: {
      GET: vi.fn(async (path: string, init: { params: { path: Record<string, unknown> } }) => {
        gets.push({ path, id: Object.values(init.params.path)[0] });
        return answer;
      }),
    } as unknown as typeof actual.api,
  };
});

import { DownloadFilesButton } from "./DownloadFiles";

afterEach(() => {
  cleanup();
  gets.length = 0;
  answer = {};
});

describe("Download files", () => {
  it("asks the job's or the workflow's route by its id and saves the zip under its name", async () => {
    const created: string[] = [];
    URL.createObjectURL = vi.fn(() => "blob:x");
    URL.revokeObjectURL = vi.fn();
    const click = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (this: HTMLAnchorElement) {
      created.push(this.download);
    });
    answer = { data: new Blob(["zip"]) };
    render(<DownloadFilesButton kind="job" id={7} name="nightly backup/eu" />);
    fireEvent.click(screen.getByRole("button", { name: "Download files" }));
    await waitFor(() => expect(created).toEqual(["job-nightly_backup_eu.zip"]));
    expect(gets).toEqual([{ path: "/jobs/{jobId}/download", id: 7 }]);
    cleanup();

    render(<DownloadFilesButton kind="workflow" id={3} name="chain" />);
    fireEvent.click(screen.getByRole("button", { name: "Download files" }));
    await waitFor(() => expect(created).toEqual(["job-nightly_backup_eu.zip", "workflow-chain.zip"]));
    expect(gets[1]).toEqual({ path: "/workflows/{workflowId}/download", id: 3 });
    click.mockRestore();
  });

  it("says why when the server refuses", async () => {
    answer = { error: { code: "unsynced", message: "the job's repository has not been synced" } };
    render(<DownloadFilesButton kind="job" id={7} name="nightly" />);
    fireEvent.click(screen.getByRole("button", { name: "Download files" }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toMatch(/has not been synced/));
  });
});
