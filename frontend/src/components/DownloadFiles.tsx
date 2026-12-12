import { useState } from "react";
import { api, errMsg } from "../api/client";
import { Btn } from "./ui";

// Download files (2.6.0, question 278). The files of a Git-owned job or
// workflow with what it needs (its script, its schedules and, for a workflow,
// every job and sub-workflow its steps reach), as a zip laid out as the
// repository holds them, with a README naming what the files do not carry.
//
// It is how a definition is handed to another agency: its people commit the
// files to their own repository and sync it. It replaced "Give to an agency…",
// which committed them itself and was a global administrator's; a download is
// a read, so the button is offered to anyone who reads the row. Nothing is
// recorded, and nobody is told when the original changes.
export const DOWNLOAD_FILES_HINT =
  "A zip of this definition's files with what it needs, and a README. To give it to another agency, hand them the files: they commit them to their own repository and sync it. Nothing is recorded.";

export function DownloadFilesButton({ kind, id, name }: { kind: "job" | "workflow"; id: number | string; name: string }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const download = async () => {
    setBusy(true);
    setErr(null);
    const { data, error } =
      kind === "job"
        ? await api.GET("/jobs/{jobId}/download", { params: { path: { jobId: Number(id) } }, parseAs: "blob" })
        : await api.GET("/workflows/{workflowId}/download", { params: { path: { workflowId: Number(id) } }, parseAs: "blob" });
    setBusy(false);
    if (error || !data) {
      setErr(error ? errMsg(error) : "the files could not be read");
      return;
    }
    const url = URL.createObjectURL(data as unknown as Blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${kind}-${name.replace(/[^A-Za-z0-9._-]+/g, "_")}.zip`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  };
  return (
    <>
      <Btn small onClick={() => void download()} disabled={busy} title={DOWNLOAD_FILES_HINT}>
        {busy ? "Working…" : "Download files"}
      </Btn>
      {err && (
        <span role="alert" style={{ fontSize: "inherit" }}>
          Download files: {err}
        </span>
      )}
    </>
  );
}
