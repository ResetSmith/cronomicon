-- 1750_delivery_rule down: lossy. Agents' storage reports and features, the
-- agencies' storage switches and file delivery on bindings are dropped.
ALTER TABLE reference_bindings DROP COLUMN delivery;
ALTER TABLE agencies DROP COLUMN refuse_disk_storage;
ALTER TABLE runners DROP COLUMN features;
ALTER TABLE runners DROP COLUMN secret_storage;
