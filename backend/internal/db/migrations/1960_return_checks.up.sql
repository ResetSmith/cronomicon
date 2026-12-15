-- 2.6.1 HO5: a definition kept in the app with something to check.
--
-- The return (HO-9) keeps a definition in the app even when what its mark was
-- judged on changed after the mark (the owner, 2026-12-13: "move anyways with
-- a warning/notice"), and says what was not judged: its file or its script's
-- run type changed after the mark, or a script or schedule it names went with
-- it. That is said once at the sync; this keeps it until someone opens the
-- definition in the app's editor and saves it (which runs every check the
-- editor has), so that a notice can list it under its agency and its panel and
-- editor can say it.
--
-- Written by the sync's return, in its transaction; cleared by a save in the
-- editor, a revision restored (a save), and a handover back to the repository.
-- notes is a JSON array of sentences. No foreign key: a definition that is
-- deleted takes its row with it, by the triggers below, as definition_moves'
-- (a rebuild of jobs, workflows or schedules must re-create them).
CREATE TABLE definition_return_checks (
    kind        TEXT NOT NULL CHECK (kind IN ('job', 'workflow', 'schedule')),
    uid         TEXT NOT NULL,
    notes       TEXT NOT NULL,
    returned_at TEXT NOT NULL,
    PRIMARY KEY (kind, uid)
);

CREATE TRIGGER definition_return_checks_job_gone AFTER DELETE ON jobs
BEGIN
    DELETE FROM definition_return_checks WHERE kind = 'job' AND uid = OLD.uid;
END;

CREATE TRIGGER definition_return_checks_workflow_gone AFTER DELETE ON workflows
BEGIN
    DELETE FROM definition_return_checks WHERE kind = 'workflow' AND uid = OLD.uid;
END;

CREATE TRIGGER definition_return_checks_schedule_gone AFTER DELETE ON schedules
BEGIN
    DELETE FROM definition_return_checks WHERE kind = 'schedule' AND uid = OLD.uid;
END;
