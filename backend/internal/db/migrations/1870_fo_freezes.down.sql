-- Reverse 1870. LOSSY: every role loses Manage freezes, so the release this
-- rolls back to gates freezes on compose and configureApp again (it never read
-- the column); runs lose the record of an override. Real DROP COLUMNs, as 990's
-- down, so a re-up's ADD COLUMN does not collide.
ALTER TABLE runs DROP COLUMN freeze_override;
ALTER TABLE roles DROP COLUMN manage_freezes;
