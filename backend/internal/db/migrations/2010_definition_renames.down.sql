-- Lossy: the former names go (a trigger that calls a definition by one stops
-- reaching it), and so do the 'renamed' revisions. A renamed definition keeps
-- its new name.
DROP TRIGGER IF EXISTS definition_former_names_job_gone;
DROP TRIGGER IF EXISTS definition_former_names_workflow_gone;
DROP TABLE IF EXISTS definition_former_names;

CREATE TABLE definition_revisions_old (
    id             TEXT PRIMARY KEY,
    kind           TEXT NOT NULL CHECK (kind IN ('job','workflow','schedule')),
    source         TEXT NOT NULL,
    name           TEXT NOT NULL,
    revision_no    INTEGER NOT NULL,
    action         TEXT NOT NULL CHECK (action IN ('created','updated','deleted','restored','handed_over','returned')),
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
 WHERE action <> 'renamed';

DROP TABLE definition_revisions;
ALTER TABLE definition_revisions_old RENAME TO definition_revisions;

CREATE INDEX idx_definition_revisions_age ON definition_revisions(created_at);
CREATE INDEX idx_definition_revisions_uid ON definition_revisions(uid);
CREATE UNIQUE INDEX uq_definition_revisions ON definition_revisions(kind, uid, revision_no) WHERE uid IS NOT NULL;
