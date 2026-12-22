import { c } from "../../theme";

// 2.7.2 (F14) — a RUNNER's status: its words, its colour, and whether an
// agent is on the other end to answer. Three files had their own
// isReachable, three their own words, and the Runners list drew a runner's
// status through the RUN vocabulary's statusLabel.

/**
 * isReachable: is there an agent to answer (FX-7)? `degraded` still
 * heartbeats and holds work; `draining` is on its way out and `offline` has
 * nobody to ask.
 */
export function isReachable(status?: string | null): boolean {
  return status === "online" || status === "degraded";
}

/** runnerStatusLabel is a runner's status as a label: "Online", "Draining", … ("Offline" for none). */
export function runnerStatusLabel(status?: string | null): string {
  switch (status) {
    case "online":
      return "Online";
    case "degraded":
      return "Degraded";
    case "draining":
      return "Draining";
    case "offline":
    case null:
    case undefined:
    case "":
      return "Offline";
    default:
      return status.charAt(0).toUpperCase() + status.slice(1);
  }
}

/** runnerStatusWord is the same word for the middle of a sentence ("offline"). */
export function runnerStatusWord(status?: string | null): string {
  return runnerStatusLabel(status).toLowerCase();
}

/** runnerStatusColor: online green, degraded or draining orange, offline and unknown grey. */
export function runnerStatusColor(status?: string | null): string {
  switch (status) {
    case "online":
      return c.success;
    case "draining":
    case "degraded":
      return c.warning;
    default:
      return c.textSec;
  }
}
