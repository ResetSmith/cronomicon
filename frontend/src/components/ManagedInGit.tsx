import type { ReactNode } from "react";
import { useAgencyOptional } from "../agency";
import { GLOBAL_AGENCY } from "../api/access";
import { globalAgencyName } from "../globalName";
import { c } from "../theme";
import { UNKNOWN_AGENCY } from "../globalName";

// The "managed in Git" notice (2.6.0 DS5, DS-2, question 277). A definition is
// Git-owned or app-owned, never both: a Git-owned one is a file of its agency's
// repository, read-only in the app, and changed only by changing the file
// (Cronomicon never writes to a repository). The screens that meet a Git-owned
// job, workflow or schedule say so in these words, with the file and whose
// repository it is in: the three editors, the job and workflow panels, the
// Schedules list and the reactions editor. One component, so the sentence
// cannot drift between them again (it named a publish flow the app had no link
// to until 2.6.0 removed it). (A Git scope's row says it in a tooltip on its
// link to the file: a string, not this component.)

export type DefinitionKind = "job" | "workflow" | "schedule";

/** The file a definition was synced from, when the server gave a file (not a
 *  bare directory such as `jobs/`, which an older row can carry). */
export function definitionFile(sourcePath: string | null | undefined): string | null {
  const p = (sourcePath ?? "").trim().replace(/^\/+/, "");
  if (!p || p.endsWith("/")) return null;
  return p;
}

/** The name of a definition's agency, when it can be named: the built-in
 *  agency by its current name; another by the agency context's `nameOf`, or
 *  null where that knows only the id (an agency the person has no choice of,
 *  or a screen outside the context). An id is never a name to show. */
export function useAgencyWord(agencyId: string | null | undefined): string | null {
  const ctx = useAgencyOptional();
  if (!agencyId) return null;
  if (agencyId === GLOBAL_AGENCY) return ctx?.nameOf?.(agencyId) ?? globalAgencyName();
  const name = ctx?.nameOf?.(agencyId);
  return name && name !== agencyId && name !== UNKNOWN_AGENCY ? name : null;
}

export function ManagedInGit({
  kind,
  sourcePath,
  agencyId,
  editor,
  children,
}: {
  kind: DefinitionKind;
  sourcePath?: string | null;
  /** The definition's agency (a Git-owned definition's is its repository's). */
  agencyId?: string | null;
  /** In an editor: what the editor does with one (true: "edited"; a string:
   *  that verb, e.g. "copied" for the composer's clone). */
  editor?: boolean | string;
  /** What a screen adds after the sentence (the reactions editor's). */
  children?: ReactNode;
}) {
  const file = definitionFile(sourcePath);
  const name = useAgencyWord(agencyId);
  const fileWord = file ? <code style={{ fontFamily: c.mono }}>{file}</code> : "its file";
  const verb = editor === true ? "edited" : editor || "";
  return (
    <div role="note" style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6, maxWidth: 720 }}>
      This {kind} is <strong>managed in Git</strong>: read-only here.{" "}
      {agencyId === GLOBAL_AGENCY ? (
        // The built-in agency has no repository and nothing of its syncs
        // (2.5.3 CA-2, gitlab.Registry): a Git row it holds is a leftover of
        // a repository it kept from before, or of one that is gone. Telling
        // its reader that "the next sync" brings a change would be false.
        <>
          It is {fileWord} of {name}'s leftover repository, which no longer syncs: {name} runs nothing. To keep it, the
          agency whose work it is adds the file to its own repository
          {kind === "schedule" ? " (Download files gives it)" : " (Download files gives it with what it needs)"}.
        </>
      ) : (
        <>
          Change {fileWord} in {name ? `${name}'s repository` : "its agency's repository"}; the next sync brings the
          change in.
        </>
      )}
      {verb ? <> Only a {kind} built in the app is {verb} here.</> : null}
      {children ? <> {children}</> : null}
    </div>
  );
}
