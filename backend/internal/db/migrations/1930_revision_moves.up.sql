-- 2.6.1 HO-11: a definition's revisions say when it changed owner.
--
-- The state a definition built in the app had at the moment it was handed
-- over to its repository is written as a final revision, 'handed_over', and
-- the moment it came back as 'returned' (HO3). The CHECK on action named four
-- actions, so the table is rebuilt (the 170/490 pattern). Nothing else hangs
-- off it: no trigger and no foreign key names it.
CREATE TABLE definition_revisions_new (
    id             TEXT PRIMARY KEY,        -- UUIDv7
    kind           TEXT NOT NULL CHECK (kind IN ('job','workflow','schedule')),
    source         TEXT NOT NULL,           -- 'cronomicon': the history is the app's; a Git definition's is its repository's
    name           TEXT NOT NULL,
    revision_no    INTEGER NOT NULL,        -- 1-based, monotonic per (kind, uid)
    action         TEXT NOT NULL CHECK (action IN ('created','updated','deleted','restored','handed_over','returned')),
    actor          TEXT NOT NULL,
    created_at     TEXT NOT NULL,
    snapshot_json  TEXT NOT NULL,
    -- sha256 of snapshot_json. Lets a no-op save (open the editor, press Save,
    -- change nothing) skip writing a revision, so the history reads as a list of
    -- actual changes rather than of button presses.
    snapshot_digest TEXT NOT NULL,
    uid            TEXT
);

INSERT INTO definition_revisions_new
    (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
SELECT id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid
  FROM definition_revisions;

DROP TABLE definition_revisions;
ALTER TABLE definition_revisions_new RENAME TO definition_revisions;

CREATE INDEX idx_definition_revisions_age ON definition_revisions(created_at);
CREATE INDEX idx_definition_revisions_uid ON definition_revisions(uid);
CREATE UNIQUE INDEX uq_definition_revisions ON definition_revisions(kind, uid, revision_no) WHERE uid IS NOT NULL;
