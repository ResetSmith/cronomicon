// 2.7.2 (F2, UN-Q2) — the words for how a run was started. One set, read by
// History's filter, a run's detail, the By columns and the Score's readout.
// Before, the same run read "Webhook" in the filter, "token or file" on the
// Score and "Cronomicon (scheduled)" in its detail (wrong for every run no
// schedule started).
//
// The server stores five kinds: manual (a person; a setup run is manual with
// a setupAction), scheduled, reaction, workflow, and webhook (a service
// account's token, triggered_by "svc:<name>", or a file arrival,
// "watcher:<runner>"). The runs list also FILTERS by setup, which it answers
// by setup_action.

/** A trigger kind the runs list filters by: the five stored, and setup. */
export type TriggerFilter = "scheduled" | "manual" | "reaction" | "workflow" | "webhook" | "setup";

/** The filter's words, in its order. */
export const TRIGGER_WORDS: Record<TriggerFilter, string> = {
  scheduled: "Schedule",
  manual: "Manual",
  reaction: "Reaction",
  workflow: "Workflow step",
  webhook: "Token or file",
  setup: "Setup run",
};

const SVC = "svc:";
const WATCHER = "watcher:";

/**
 * runTrigger is how ONE run was started, in words: the kind and, where there
 * is one, who or what. "ops@example.com" (a person), "Schedule nightly",
 * "Reaction", "Workflow step", "Token ci", "File arrival", "Setup run by …".
 * A kind it does not know is shown as it came, never guessed at.
 */
export function runTrigger(r: {
  kind?: string | null;
  by?: string | null;
  schedule?: string | null;
  setup?: string | null;
}): string {
  const kind = (r.kind ?? "").toLowerCase();
  const by = r.by ?? "";
  if (r.setup) return by ? `Setup run by ${by}` : "Setup run";
  if (kind === "manual" || (!kind && by)) return by || "Manual";
  if (kind === "scheduled" || kind === "cron") return r.schedule ? `Schedule ${r.schedule}` : "Schedule";
  if (kind === "reaction") return "Reaction";
  if (kind === "workflow") return "Workflow step";
  if (kind === "webhook") {
    if (by.startsWith(SVC)) return `Token ${by.slice(SVC.length)}`;
    if (by.startsWith(WATCHER)) return "File arrival";
    return TRIGGER_WORDS.webhook;
  }
  return kind || "—";
}

/**
 * isFailed reports whether a run's or a workflow run's `status`, as the API
 * sends it, is a failure. The API maps every stored failure and kill to
 * "danger" (mapRunStatus), so that is the one value. 2.7.2 (F5): three checks
 * also accepted "failure" and "killed" there, which the API never sends.
 */
export function isFailed(status?: string | null): boolean {
  return status === "danger";
}

/**
 * isRawFailed is the check for a status the API does NOT map: Activity's
 * `outcome` on a run-end row, /overview's runs24h keys, Analytics' counts.
 * Kept apart and named, so a mapped status is never tested against raw words.
 */
export function isRawFailed(status?: string | null): boolean {
  return status === "failure" || status === "killed";
}

