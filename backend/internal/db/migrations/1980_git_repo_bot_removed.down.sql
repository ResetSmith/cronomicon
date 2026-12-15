-- Lossy: the columns come back with 1310's defaults, not the values they held.
ALTER TABLE git_repos ADD COLUMN bot_name TEXT NOT NULL DEFAULT 'cronomicon-bot';
ALTER TABLE git_repos ADD COLUMN bot_email TEXT NOT NULL DEFAULT 'cronomicon-bot@cronomicon.io';
