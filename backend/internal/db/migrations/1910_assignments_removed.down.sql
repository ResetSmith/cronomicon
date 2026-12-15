-- Reverse 1910. LOSSY: the two tables come back EMPTY (the record of past
-- assignments is not kept), as 1580 made them, so the release this rolls back
-- to offers no update for an assignment made before; resolved notices stay
-- resolved.
CREATE TABLE assignments (
    id             TEXT PRIMARY KEY,
    kind           TEXT NOT NULL CHECK (kind IN ('job', 'workflow')),
    origin_agency  TEXT NOT NULL,
    origin_repo    TEXT NOT NULL,
    origin_uid     TEXT NOT NULL,
    origin_name    TEXT NOT NULL,
    origin_path    TEXT NOT NULL,
    origin_commit  TEXT NOT NULL,
    target_agency  TEXT NOT NULL REFERENCES agencies(id) ON DELETE CASCADE,
    target_repo    TEXT NOT NULL,
    target_path    TEXT NOT NULL,
    target_scope   TEXT,
    commit_sha     TEXT NOT NULL,
    created_by     TEXT NOT NULL,
    created_at     TEXT NOT NULL
);
CREATE INDEX idx_assignments_origin ON assignments(origin_repo, origin_path);
CREATE INDEX idx_assignments_target ON assignments(target_repo);

CREATE TABLE assignment_files (
    assignment_id  TEXT NOT NULL REFERENCES assignments(id) ON DELETE CASCADE,
    target_path    TEXT NOT NULL,
    origin_path    TEXT NOT NULL,
    role           TEXT NOT NULL CHECK (role IN ('definition', 'script', 'schedule', 'job', 'workflow')),
    origin_hash    TEXT NOT NULL,
    committed_hash TEXT NOT NULL,
    PRIMARY KEY (assignment_id, target_path)
);
