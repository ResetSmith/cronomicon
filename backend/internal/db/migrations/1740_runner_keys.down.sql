-- 1740_runner_keys down: lossy. Every assignment is dropped and every
-- restricted key reopens to every runner of its agency, as before 2.5.7.
DROP TRIGGER IF EXISTS runners_owner_changed_drops_runner_keys;
DROP TRIGGER IF EXISTS ssh_credentials_moved_drops_runner_keys;
DROP INDEX IF EXISTS idx_runner_keys_runner;
DROP TABLE IF EXISTS runner_keys;
ALTER TABLE ssh_credentials DROP COLUMN runner_restricted;
