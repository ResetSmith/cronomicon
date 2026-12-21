-- 2.7.2 (UN-3): each person chooses a 24-hour or 12-hour clock for the times
-- the app shows them. Stored per person, beside their default agency (1500,
-- keyed by the sign-in's email). NULL is the default, 24-hour: the server
-- fills it in on GET /me/context, so nothing has to be written for a person
-- who never chooses.
ALTER TABLE user_preferences ADD COLUMN clock TEXT
    CHECK (clock IS NULL OR clock IN ('24h', '12h'));
