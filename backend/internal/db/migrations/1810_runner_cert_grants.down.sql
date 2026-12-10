-- Lossy: the grants, the source addresses and the snapshot's two values go.
DROP TRIGGER IF EXISTS runners_owner_changed_drops_cert_grants;
DROP TABLE IF EXISTS runner_cert_grants;
ALTER TABLE runners DROP COLUMN cert_source_addresses;
ALTER TABLE runner_placement_history DROP COLUMN local_keys;
ALTER TABLE runner_placement_history DROP COLUMN cert_source_addresses;
