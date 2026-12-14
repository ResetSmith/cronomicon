import { useState } from "react";
import { api, errMsg } from "../api/client";
import { Btn } from "./ui";

// Download files (2.6.0, question 278; 2.6.1 HO-7). The files of a job, a
// workflow or a schedule with what it needs (its script, its schedules and,
// for a workflow, every job and sub-workflow its steps reach), as a zip laid
// out as a repository holds them, with a README naming what the files do not
// carry.
//
// Since 2.6.1 a definition built in the app has files too: the server writes
// it as the file a repository would hold, beside its script from its agency's
// repository, and the README marks the files it wrote. Until then the button
// was a Git definition's alone. A schedule is a definition and has the button
// as well; it is addressed as its detail is (its name, its source and its
// agency), where a job and a workflow are addressed by id.
//
// It is how a definition is handed to another agency: its people commit the
// files to their own repository and sync it. It replaced "Give to an agency…",
// which committed them itself and was a global administrator's; a download is
// a read, so the button is offered to anyone who reads the row. Nothing is
// recorded, and nobody is told when the original changes.
export const DOWNLOAD_FILES_HINT =
  "A zip of this definition's files with what it needs, and a README. A definition built in the app is written as the file a repository would hold. To give it to another agency, hand them the files: they commit them to their own repository and sync it. Nothing is recorded.";

const HANDOVER_FILES_HINT =
  "A zip of the files to commit for the handover: this definition and what it uses that is marked to go, written as a repository holds them, and a README.";

export type DownloadTarget =
  | { kind: "job"; id: number | string; name: string }
  | { kind: "workflow"; id: number | string; name: string }
  | { kind: "schedule"; name: string; source: "git" | "cronomicon"; agencyId?: string };

// handover: the handover dialog's download (2.6.1): the files of what is
// marked to be handed over, and nothing of the repository's (`?handover=1`).
export function DownloadFilesButton(props: DownloadTarget & { handover?: boolean; label?: string }) {
  const { kind, name } = props;
  const handover = props.handover ? ({ handover: "1" } as const) : undefined;
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const download = async () => {
    setBusy(true);
    setErr(null);
    const { data, error } =
      props.kind === "job"
        ? await api.GET("/jobs/{jobId}/download", { params: { path: { jobId: Number(props.id) }, ...(handover ? { query: handover } : {}) }, parseAs: "blob" })
        : props.kind === "workflow"
          ? await api.GET("/workflows/{workflowId}/download", { params: { path: { workflowId: Number(props.id) }, ...(handover ? { query: handover } : {}) }, parseAs: "blob" })
          : await api.GET("/schedule-defs/{name}/download", {
              params: { path: { name: props.name }, query: { source: props.source, ...(props.agencyId ? { agencyId: props.agencyId } : {}), ...handover } },
              parseAs: "blob",
            });
    setBusy(false);
    if (error || !data) {
      setErr(error ? errMsg(error) : "the files could not be read");
      return;
    }
    const url = URL.createObjectURL(data as unknown as Blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${kind}-${name.replace(/[^A-Za-z0-9._-]+/g, "_")}${props.handover ? "-handover" : ""}.zip`;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  };
  return (
    <>
      <Btn small onClick={() => void download()} disabled={busy} title={props.handover ? HANDOVER_FILES_HINT : DOWNLOAD_FILES_HINT}>
        {busy ? "Working…" : (props.label ?? "Download files")}
      </Btn>
      {err && (
        <span role="alert" style={{ fontSize: "inherit" }}>
          Download files: {err}
        </span>
      )}
    </>
  );
}
