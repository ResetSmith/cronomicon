import { useSyncExternalStore, type CSSProperties } from "react";
import { fmtRelative, fmtStamp, fmtStampFull } from "../utils/datetime";

// 2.7.2 (UN-1, UN-Q12, UN-Q14) — the one way a moment is drawn.
//
// Absolute (the default): the stamp ("Dec 21, 14:22"; fmtStampFull with
// `full`), the relative words in the title. For anything a person lines up
// against something else: a run's start, a fire, a change, a deferred run.
//
// `relative`: the relative words ("3m ago", "in 2h"), the full stamp in the
// title, and the label ticks (every 30 s) while it is on screen. For liveness
// (a runner's heartbeat, a run in flight) and the Dashboard.
//
// It is a <time>, so the machine-readable instant is always there.

// One timer for every relative label on the page, started by the first and
// stopped with the last.
const TICK_MS = 30_000;
const listeners = new Set<() => void>();
let timer: ReturnType<typeof setInterval> | undefined;
let tick = 0;

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  if (timer === undefined) {
    timer = setInterval(() => {
      tick++;
      for (const l of listeners) l();
    }, TICK_MS);
  }
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && timer !== undefined) {
      clearInterval(timer);
      timer = undefined;
    }
  };
}
const noSubscribe = () => () => {};

// useNow is the current time, re-read every 30 s while `enabled`.
export function useNow(enabled = true): number {
  useSyncExternalStore(enabled ? subscribe : noSubscribe, () => (enabled ? tick : 0));
  return Date.now();
}

export function When({
  iso,
  relative = false,
  full = false,
  empty = "—",
  style,
}: {
  iso?: string | null;
  relative?: boolean;
  full?: boolean;
  empty?: string;
  style?: CSSProperties;
}) {
  const now = useNow(relative);
  if (iso == null || iso === "" || Number.isNaN(Date.parse(iso))) {
    return <span style={style}>{iso ? iso : empty}</span>;
  }
  const stamp = full ? fmtStampFull(iso) : fmtStamp(iso, now);
  const words = fmtRelative(iso, now);
  return (
    <time dateTime={iso} title={relative ? fmtStampFull(iso) : words} style={style}>
      {relative ? words : stamp}
    </time>
  );
}
