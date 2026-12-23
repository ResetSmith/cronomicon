import { useEffect, type ReactNode } from "react";
import { api } from "../../api/client";
import type { components } from "../../api/schema";
import { paged, useLiveGet } from "../../hooks";
import { LastRunCell, NextRunCell, StatusStrip, StripRow, TrendCell } from "../../components/panelParts";
import type { Workflow } from "./shared";

// 2.7.2 — the top of a workflow's panel, as a job's: how its last run went, how
// the last ones did, when it runs next. It asks for its own page of runs: the
// table below keeps the sort and the page a person chose, and may be folded, so
// what it shows is not always the newest.

type WorkflowRun = components["schemas"]["WorkflowRun"];

export function WorkflowStatusStrip({
  w,
  refresh,
  onTotal,
  children,
}: {
  w: Workflow;
  refresh: number;
  /** How many runs it has had, for the heading of the table below, which may be folded; null while unread. */
  onTotal?: (n: number | null) => void;
  children?: ReactNode;
}) {
  const q = useLiveGet<unknown>(
    () =>
      api.GET("/workflow-runs", {
        params: {
          query: {
            page: 1,
            pageSize: 25,
            ...(w.uid ? { workflowUid: w.uid } : { workflowName: w.name, ...(w.source ? { workflowSource: w.source as "git" | "cronomicon" } : {}) }),
          },
        },
      }),
    [w.uid, w.name, w.source, refresh],
    (d) => paged<WorkflowRun>(d).items.some((r) => r.status === "running" || r.status === "queued"),
  );
  const pg = paged<WorkflowRun>(q.data);
  const total = q.data && !q.error ? pg.totalItems : null;
  useEffect(() => {
    onTotal?.(total);
  }, [total, onTotal]);
  return (
    <StatusStrip>
      <LastRunCell
        runs={pg.items}
        loading={q.loading}
        error={q.error}
        neverRan={!q.loading && !q.error && pg.totalItems === 0}
        how="Run it to start recording history."
      />
      <TrendCell runs={pg.items} />
      <NextRunCell paused={!!w.disabled} at={w.nextRunAt} />
      {children && <StripRow>{children}</StripRow>}
    </StatusStrip>
  );
}
