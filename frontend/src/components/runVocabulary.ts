import { count } from "../utils/words";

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
 * The one name of the column, field and filter that hold runTrigger's words
 * (2.7.2 P12-7). It was "User", "Trigger" and "By" on four screens. A person's
 * own act (the Change Log) keeps "User".
 */
export const TRIGGERED_BY = "Triggered By";

/**
 * actorLabel is who did something, where the record holds the server's own name
 * for it: a service account's "svc:ci" is "Token ci", a file watch's
 * "watcher:<runner>" is "File arrival". Anyone else is as written. The stored
 * value is what filters and exports use.
 */
export function actorLabel(actor: string): string {
  if (actor.startsWith(SVC)) return `Token ${actor.slice(SVC.length)}`;
  if (actor.startsWith(WATCHER)) return "File arrival";
  return actor;
}

/**
 * runTrigger is how ONE run was started, in words: the kind and, where there
 * is one, who or what. "ops@example.com" (a person), "Schedule nightly",
 * "Reaction", "Workflow step of nightly-load", "Token ci", "File arrival",
 * "Setup run by …".
 * A kind it does not know is shown as it came, never guessed at.
 */
export function runTrigger(r: {
  kind?: string | null;
  by?: string | null;
  schedule?: string | null;
  setup?: string | null;
  /** The workflow whose step the run was (Run.workflowName). */
  workflow?: string | null;
}): string {
  const kind = (r.kind ?? "").toLowerCase();
  const by = r.by ?? "";
  if (r.setup) return by ? `Setup run by ${by}` : "Setup run";
  if (kind === "manual" || (!kind && by)) return by || "Manual";
  if (kind === "scheduled" || kind === "cron") return r.schedule ? `Schedule ${r.schedule}` : "Schedule";
  if (kind === "reaction") return "Reaction";
  if (kind === "workflow") return r.workflow ? `Workflow step of ${r.workflow}` : "Workflow step";
  if (kind === "webhook") {
    const who = actorLabel(by);
    return who !== by ? who : TRIGGER_WORDS.webhook;
  }
  return kind || "—";
}

/**
 * inWorkflow says that a run, or one job's runs taken together, belong to
 * something larger (the owner, 2026-12-22): "in nightly-load", beside the
 * job's name wherever a failed job is listed. "" for runs on their own; "some
 * in …" where only some of them were a workflow's step. The runs come newest
 * first, and the newest one's workflow is the one named.
 */
export function inWorkflow(runs: { workflowName?: string | null; workflowTraceId?: string | null }[]): string {
  // A step whose workflow the API does not name (another agency's, before
  // 2.4.2) is still a step.
  const of = runs.map((r) => r.workflowName || (r.workflowTraceId ? "a workflow" : ""));
  const names = [...new Set(of.filter(Boolean))];
  if (names.length === 0) return "";
  const more = names.length > 1 ? ` and ${count(names.length - 1, "other")}` : "";
  return `${of.every(Boolean) ? "in" : "some in"} ${names[0]}${more}`;
}

/**
 * isFailed reports whether a run's or a workflow run's `status`, as the API
 * sends it, is a failure. The API maps every stored failure and kill to
 * "danger" (mapRunStatus), so that is the one value. 2.7.2 (F5): three checks
 * also accepted "failure" and "killed" there, which the API never sends.
 */
//
// The three places that read RAW statuses (Activity's outcome, /overview's
// runs24h keys, Analytics' counts) test the raw words themselves.
export function isFailed(status?: string | null): boolean {
  return status === "danger";
}

