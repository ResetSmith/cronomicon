-- Lossy: whether each reaction stated its source is dropped; what it resolved
-- to stays in on_source.
ALTER TABLE reactions DROP COLUMN on_source_stated;
