-- Lossy: the groups each job names, and each run's copy, are dropped. A job
-- that named groups then runs against its whole scope, as a 2.6.2 job with no
-- target host does. Give such a job a target host, or pause it, before going
-- back.
ALTER TABLE runs DROP COLUMN target_groups;
ALTER TABLE jobs DROP COLUMN target_groups;
