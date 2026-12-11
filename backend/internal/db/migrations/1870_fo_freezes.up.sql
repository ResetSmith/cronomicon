-- 1870 (2.5.9 FO, .aidata/20261207-2.5.9.md): managing freezes, and running
-- during one.
--
-- FO-10, FO-12: the eighth permission, Manage freezes. It sets, schedules and
-- lifts freezes (an agency's freeze calendars, the administration's catalogue
-- freezes, the installation freeze) and lets its holder start one run through
-- a freeze. As 990 added compose: a column with its own CHECK, and the built-in
-- admin role the only one given it, so global administrators keep the
-- installation freeze; every other role that holds compose (or configureApp on
-- every agency) loses the freezes it could set before, which `cronomicon
-- preflight` lists before the upgrade.
ALTER TABLE roles ADD COLUMN manage_freezes INTEGER NOT NULL DEFAULT 0 CHECK (manage_freezes IN (0, 1));
UPDATE roles SET manage_freezes = 1 WHERE name = 'admin';

-- FO-6: a run started through a freeze says so. JSON, written once by the run
-- writer at insert (never by a later UPDATE: the claim and the freeze tick
-- read it, FO-13): who, the reason, when, the relation, and each freeze
-- overridden (the installation's with its setAt; a calendar's uid, name,
-- agency and day). NULL for every other run.
ALTER TABLE runs ADD COLUMN freeze_override TEXT;
