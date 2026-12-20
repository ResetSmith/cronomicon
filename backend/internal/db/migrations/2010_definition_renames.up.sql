-- 2.7.1 NM: a job or a workflow built in the app is renamed and stays itself.
--
-- A rename is recorded as a revision of its own, 'renamed', so the
-- definition's history says when its name changed. The CHECK on action does
-- not take it, so the table is rebuilt (the 1930 pattern). Nothing else hangs
-- off it: no trigger and no foreign key names it.
CREATE TABLE definition_revisions_new (
    id             TEXT PRIMARY KEY,        -- UUIDv7
    kind           TEXT NOT NULL CHECK (kind IN ('job','workflow','schedule')),
    source         TEXT NOT NULL,
    name           TEXT NOT NULL,           -- the name the definition had when the revision was written
    revision_no    INTEGER NOT NULL,        -- 1-based, monotonic per (kind, uid)
    action         TEXT NOT NULL CHECK (action IN ('created','updated','deleted','restored','handed_over','returned','renamed')),
    actor          TEXT NOT NULL,
    created_at     TEXT NOT NULL,
    snapshot_json  TEXT NOT NULL,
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

-- The names a definition had before. History finds a run by either name
-- (NM-Q2), and the rename dialog says when a new name is another
-- definition's former name (a trigger by a former name reaches nothing since
-- the owner's decision of 2026-12-20). One row per rename:
-- the name the definition left, in the agency that held it.
--
-- No foreign key, as definition_moves: the uid is not a key the two tables
-- share. A definition that is deleted (purged, or pruned after a handover)
-- takes its former names with it, by the triggers below; a rebuild of jobs or
-- workflows drops these triggers and must make them again.
CREATE TABLE definition_former_names (
    kind         TEXT NOT NULL CHECK (kind IN ('job', 'workflow')),
    uid          TEXT NOT NULL,
    name         TEXT NOT NULL,
    owner_agency TEXT NOT NULL,
    renamed_at   TEXT NOT NULL,
    renamed_by   TEXT NOT NULL
);

CREATE INDEX idx_definition_former_names_uid ON definition_former_names(kind, uid);
CREATE INDEX idx_definition_former_names_name ON definition_former_names(kind, name, owner_agency);

CREATE TRIGGER definition_former_names_job_gone AFTER DELETE ON jobs
BEGIN
    DELETE FROM definition_former_names WHERE kind = 'job' AND uid = OLD.uid;
END;

CREATE TRIGGER definition_former_names_workflow_gone AFTER DELETE ON workflows
BEGIN
    DELETE FROM definition_former_names WHERE kind = 'workflow' AND uid = OLD.uid;
END;
