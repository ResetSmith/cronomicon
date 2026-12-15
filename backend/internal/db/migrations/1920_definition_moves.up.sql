-- 2.6.1 HO-2: a definition changes owner and stays itself.
--
-- A MARK is a composer's statement, in the app, that a definition is to change
-- owner: a job, a workflow or a schedule built in the app that is to be handed
-- over to its agency's repository (direction 'handover'), or one managed in
-- Git that is to be kept in the app when its file is removed ('return', built
-- in HO3). The repository's side of the agreement is its file, added or
-- removed; the sync that finds it makes the move, on the same row, so the uid
-- and everything keyed on it stay (HO-1, HO-2).
--
-- One mark per definition. It lasts until it is taken up or withdrawn
-- (question 285); who set it and when are kept for the notice that a mark has
-- waited (handover_waiting) and for the record.
--
-- No foreign key: a definition's uid is not a key the three tables share. A
-- definition that is deleted (purged from the recycle bin, or pruned) takes
-- its mark with it, by the triggers below, as its reactions and pauses go.
-- A rebuild of jobs, workflows or schedules drops these triggers and must
-- make them again.
CREATE TABLE definition_moves (
    kind      TEXT NOT NULL CHECK (kind IN ('job', 'workflow', 'schedule')),
    uid       TEXT NOT NULL,
    direction TEXT NOT NULL CHECK (direction IN ('handover', 'return')),
    marked_by TEXT NOT NULL,
    marked_at TEXT NOT NULL,
    PRIMARY KEY (kind, uid)
);

CREATE TRIGGER definition_moves_job_gone AFTER DELETE ON jobs
BEGIN
    DELETE FROM definition_moves WHERE kind = 'job' AND uid = OLD.uid;
END;

CREATE TRIGGER definition_moves_workflow_gone AFTER DELETE ON workflows
BEGIN
    DELETE FROM definition_moves WHERE kind = 'workflow' AND uid = OLD.uid;
END;

CREATE TRIGGER definition_moves_schedule_gone AFTER DELETE ON schedules
BEGIN
    DELETE FROM definition_moves WHERE kind = 'schedule' AND uid = OLD.uid;
END;

-- A mark also ends when its definition goes to the recycle bin (HO-11: a
-- binned definition is not marked; a restore brings it back unmarked, to be
-- marked again by someone who means it) and when it changes agency (a global
-- administrator's repair: the mark was a composer of the old agency's, and
-- the new agency's repository must not take it up on their word; HO-2, both
-- sides agree). Found by the review of HO2.

CREATE TRIGGER definition_moves_job_binned AFTER UPDATE OF deleted_at ON jobs
WHEN NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL
BEGIN
    DELETE FROM definition_moves WHERE kind = 'job' AND uid = NEW.uid;
END;

CREATE TRIGGER definition_moves_job_moved AFTER UPDATE OF owner_agency ON jobs
WHEN COALESCE(NEW.owner_agency, '') <> COALESCE(OLD.owner_agency, '')
BEGIN
    DELETE FROM definition_moves WHERE kind = 'job' AND uid = NEW.uid;
END;

CREATE TRIGGER definition_moves_workflow_binned AFTER UPDATE OF deleted_at ON workflows
WHEN NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL
BEGIN
    DELETE FROM definition_moves WHERE kind = 'workflow' AND uid = NEW.uid;
END;

CREATE TRIGGER definition_moves_workflow_moved AFTER UPDATE OF owner_agency ON workflows
WHEN COALESCE(NEW.owner_agency, '') <> COALESCE(OLD.owner_agency, '')
BEGIN
    DELETE FROM definition_moves WHERE kind = 'workflow' AND uid = NEW.uid;
END;

CREATE TRIGGER definition_moves_schedule_binned AFTER UPDATE OF deleted_at ON schedules
WHEN NEW.deleted_at IS NOT NULL AND OLD.deleted_at IS NULL
BEGIN
    DELETE FROM definition_moves WHERE kind = 'schedule' AND uid = NEW.uid;
END;

CREATE TRIGGER definition_moves_schedule_moved AFTER UPDATE OF owner_agency ON schedules
WHEN COALESCE(NEW.owner_agency, '') <> COALESCE(OLD.owner_agency, '')
BEGIN
    DELETE FROM definition_moves WHERE kind = 'schedule' AND uid = NEW.uid;
END;
