import type { ReactNode } from "react";
import type { components } from "../../api/schema";
import { When } from "../../components/ui";
import { LastRunCell, NextRunCell, StatusStrip, StripRow, TrendCell } from "../../components/panelParts";

// 2.7.2 — the top of a job's panel: is it healthy, how has it been doing, when
// does it run next. The first cell wears the last run's colour; everything
// under the strip is the job's setup and stays quiet.

type Job = components["schemas"]["Job"];
type Run = components["schemas"]["Run"];

export function JobStatusStrip({
  job,
  runs,
  loading,
  error,
  neverRan,
  facts,
  children,
}: {
  job: Job;
  /** The newest runs, newest first. */
  runs: Run[];
  loading?: boolean;
  error?: string | null;
  neverRan: boolean;
  /** What is out of the ordinary now (a suppressed fire, a wait), under the three cells. */
  facts?: ReactNode;
  /** The notes' line. */
  children?: ReactNode;
}) {
  return (
    <StatusStrip>
      <LastRunCell runs={runs} loading={loading} error={error} neverRan={neverRan} how="Run it to start recording history." />
      <TrendCell runs={runs} />
      <NextRunCell paused={job.status === "paused"} at={job.nextRunAt}>
        {job.pendingRunAt && (
          <>
            Scheduled ad-hoc run: <When iso={job.pendingRunAt} />
          </>
        )}
      </NextRunCell>
      {facts && <StripRow>{facts}</StripRow>}
      {children && <StripRow>{children}</StripRow>}
    </StatusStrip>
  );
}
