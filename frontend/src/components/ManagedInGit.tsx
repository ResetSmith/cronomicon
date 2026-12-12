import type { ReactNode } from "react";
import { useAgencyOptional } from "../agency";
import { GLOBAL_AGENCY } from "../api/access";
import { globalAgencyName } from "../globalName";
import { c } from "../theme";

// The "managed in Git" notice (2.6.0 DS5, DS-2, question 277). A definition is
// Git-owned or app-owned, never both: a Git-owned one is a file of its agency's
// repository, read-only in the app, and changed only by changing the file
// (Cronomicon never writes to a repository). Every screen that meets one says
// so in these words, with the file and whose repository it is in: the three
// editors, the job and workflow panels, the Schedules list and the reactions
// editor. One component, so the sentence cannot drift between them again (it
// named a publish flow the app had no link to until 2.6.0 removed it).

export type DefinitionKind = "job" | "workflow" | "schedule" | "scope";

/** The file a definition was synced from, when the server gave a file (not a
 *  bare directory such as `jobs/`, which an older row can carry). */
export function definitionFile(sourcePath: string | null | undefined): string | null {
  const p = (sourcePath ?? "").trim().replace(/^\/+/, "");
  if (!p || p.endsWith("/")) return null;
  return p;
}

/** Whose repository a Git-owned definition is in, in words: "Operations's
 *  repository", or "its agency's repository" when the agency cannot be named
 *  (one the person has no choice of, or a row that does not say). */
export function useRepositoryWords(agencyId: string | null | undefined): string {
  const ctx = useAgencyOptional();
  if (!agencyId) return "its agency's repository";
  const name = agencyId === GLOBAL_AGENCY ? (ctx?.nameOf(agencyId) ?? globalAgencyName()) : ctx?.nameOf(agencyId);
  // nameOf answers the id itself for an agency it does not know: an id is
  // not a name to show.
  if (!name || (name === agencyId && agencyId !== GLOBAL_AGENCY)) return "its agency's repository";
  return `${name}'s repository`;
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
  /** In an editor: says that only a definition built in the app is edited there. */
  editor?: boolean;
  /** Anything a screen adds after the sentence (the reactions editor's key). */
  children?: ReactNode;
}) {
  const file = definitionFile(sourcePath);
  const repo = useRepositoryWords(agencyId);
  return (
    <div role="note" style={{ fontSize: c.fontSm, color: c.textSec, lineHeight: 1.6, maxWidth: 720 }}>
      This {kind} is <strong>managed in Git</strong>: read-only here. Change{" "}
      {file ? <code style={{ fontFamily: c.mono }}>{file}</code> : "its file"} in {repo}; the next sync brings the change in.
      {editor ? <> Only a {kind} built in the app is edited here.</> : null}
      {children ? <> {children}</> : null}
    </div>
  );
}
