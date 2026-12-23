-- Lossy: every person's clock choice is dropped; the app before 2.7.2 shows
-- times as each screen did then.
ALTER TABLE user_preferences DROP COLUMN clock;
