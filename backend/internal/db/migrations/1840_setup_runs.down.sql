DROP INDEX IF EXISTS runs_setup_active;
ALTER TABLE runs DROP COLUMN become_secret;
ALTER TABLE runs DROP COLUMN setup_action;
