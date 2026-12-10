-- 1820_scope_ssh_auth (2.5.8 SC3c: SC-8).
--
-- How a scope's hosts are reached: 'key' (the default, as before) or
-- 'certificate' (every host logs in with a run's certificate, signed by the
-- scope's agency's issuer). An operator overlay like the scope's runners and
-- tags: never parsed from Git, and absent from the Git scope upsert's column
-- list and its ON CONFLICT update (TestSyncPreservesScopeSSHAuth).
ALTER TABLE scopes ADD COLUMN ssh_auth TEXT NOT NULL DEFAULT 'key' CHECK (ssh_auth IN ('key', 'certificate'));

-- A certificate scope stays in its agency (SC-8): its CA and grants are the
-- agency's. The writers refuse first with their own answer (409
-- certificate_scope_fixed); this keeps any other writer from moving one,
-- also in the statement that switches it back to keys (switch it first).
CREATE TRIGGER scopes_certificate_stays
BEFORE UPDATE OF owner_agency ON scopes
WHEN OLD.ssh_auth = 'certificate' AND OLD.owner_agency IS NOT NEW.owner_agency
BEGIN
    SELECT RAISE(ABORT, 'certificate_scope_fixed: a scope that logs in with certificates stays in its agency');
END;
