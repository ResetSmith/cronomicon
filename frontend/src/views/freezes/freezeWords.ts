// 2.5.9 FO-4, FO-6, FO-9: the freezes in force, and a run started through
// them, in words: the same words the server's record and alert use
// (calendar.FreezeInForce.Words), so a screen and an alert name a freeze alike.
import type { components } from "../../api/schema";

export type FreezeInForce = components["schemas"]["FreezeInForce"];
export type FreezeInForceView = components["schemas"]["FreezeInForceView"];
export type FreezeOverrideRecord = components["schemas"]["FreezeOverride"];

/** One freeze: "the installation freeze (year-end)", "the freeze calendar audit of FIN (close)". */
export function freezeWords(f: FreezeInForce): string {
  if (f.kind === "installation") return f.reason ? `the installation freeze (${f.reason})` : "the installation freeze";
  let w = `the freeze calendar ${f.name ?? ""}`;
  if (f.agency) w += ` of ${f.agency}`;
  if (f.label) w += ` (${f.label})`;
  return w;
}

/** Several freezes, joined. */
export function freezesWords(fs: readonly FreezeInForce[] | undefined): string {
  return (fs ?? []).map(freezeWords).join("; ");
}

/** Who may start a run through a freeze of this kind (FO-2), for a reader who may not. */
export function whoMayOverride(f: FreezeInForce): string {
  return f.kind === "installation"
    ? "someone holding Manage freezes, with the run's own permission, on one grant that reaches every agency"
    : "someone holding Manage freezes, with the run's own permission, on one grant that covers the run's scope in its agency";
}
