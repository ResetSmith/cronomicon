-- Lossy: when each reaction began watching is dropped, and a reaction made or
-- changed within the reactor's 15-minute overlap window may fire again for a
-- completion from before it.
ALTER TABLE reactions DROP COLUMN watch_from;
