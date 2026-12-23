// 2.7.2 (F17): whether a job has a schedule that fires it. Jobs and the
// Dashboard had byte-identical copies.
export const isScheduled = (j: { schedule?: string | null }): boolean => !!j.schedule && j.schedule.toLowerCase() !== "manual";
