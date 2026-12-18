-- 2.7.0: a job may name inventory groups of its scope as its target, where it
-- could name one host (target_host) or nothing (the whole scope).
--
-- jobs.target_groups is the job's own list, a JSON array of group NAMES ('[]'
-- for none). A job names one host or groups, never both: the composer and
-- sync refuse the pair, so no CHECK is needed to hold it (and a CHECK that
-- failed inside sync's upsert would roll the whole sync back).
--
-- runs.target_groups is the run's copy, stamped by the one run writer
-- (scheduler.InsertRun) from the job's row when the run names no targeting of
-- its own, as runs.target_host is the run's copy of the job's host. NULL for
-- none, so a run of a job with no groups is written as it was. The names are
-- kept, not the members: which hosts a group holds is read when the run
-- starts, so a host added to the group later is included.
ALTER TABLE jobs ADD COLUMN target_groups TEXT NOT NULL DEFAULT '[]';
ALTER TABLE runs ADD COLUMN target_groups TEXT;
