-- Lossy: the 'handed_over' and 'returned' revisions go (the CHECK they are
-- rebuilt under does not take them).
CREATE TABLE definition_revisions_old (
    id             TEXT PRIMARY KEY,
    kind           TEXT NOT NULL CHECK (kind IN ('job','workflow','schedule')),
    source         TEXT NOT NULL,
    name           TEXT NOT NULL,
    revision_no    INTEGER NOT NULL,
    action         TEXT NOT NULL CHECK (action IN ('created','updated','deleted','restored')),
    actor          TEXT NOT NULL,
    created_at     TEXT NOT NULL,
    snapshot_json  TEXT NOT NULL,
    snapshot_digest TEXT NOT NULL,
    uid            TEXT
);

INSERT INTO definition_revisions_old
    (id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid)
SELECT id, kind, source, name, revision_no, action, actor, created_at, snapshot_json, snapshot_digest, uid
  FROM definition_revisions
 WHERE action IN ('created','updated','deleted','restored');

DROP TABLE definition_revisions;
ALTER TABLE definition_revisions_old RENAME TO definition_revisions;

CREATE INDEX idx_definition_revisions_age ON definition_revisions(created_at);
CREATE INDEX idx_definition_revisions_uid ON definition_revisions(uid);
CREATE UNIQUE INDEX uq_definition_revisions ON definition_revisions(kind, uid, revision_no) WHERE uid IS NOT NULL;
