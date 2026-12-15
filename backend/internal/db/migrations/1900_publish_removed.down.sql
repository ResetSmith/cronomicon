-- Reverse 1900. LOSSY: the column comes back with `admin` holding the
-- permission and every other role without it (who held it is not kept), and
-- `approver` comes back as it shipped only where it is gone: grants and
-- service accounts the up moved to `operator` stay there, and an `approver`
-- the up kept stays an ordinary role.
ALTER TABLE roles ADD COLUMN publish_schedule INTEGER NOT NULL DEFAULT 0 CHECK (publish_schedule IN (0,1));
UPDATE roles SET publish_schedule = 1 WHERE name = 'admin';
INSERT OR IGNORE INTO roles (name, description, builtin, rank, trigger_jobs, kill_jobs, publish_schedule)
VALUES ('approver', 'Runs jobs and publishes definitions to GitLab.', 1, 2, 1, 1, 1);
