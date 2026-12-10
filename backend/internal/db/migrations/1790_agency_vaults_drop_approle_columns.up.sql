-- 1790_agency_vaults_drop_approle_columns (2.5.8 SC2; 2.5.5's "Noticed",
-- moved here on 2026-11-18).
--
-- 2.5.5 (migration 1720) moved an agency's connection into provider,
-- settings_json and the one sealed credential_enc, and its boot pass
-- (RunStoreCredentialPass) converted the rows from before and emptied the two
-- AppRole tokens. The old columns stayed for 1720's down. They go now, and the
-- pass with them.
--
-- A database whose pass has not converted every row would lose those
-- credentials here, so the binary refuses to migrate such a database before
-- this runs and changes nothing (db.UnconvertedStoreCredentials, called by
-- Migrate): it says to start 2.5.6 or 2.5.7 once first, and `cronomicon
-- preflight` reports the same.
ALTER TABLE agency_vaults DROP COLUMN role_id_enc;
ALTER TABLE agency_vaults DROP COLUMN secret_id_enc;
ALTER TABLE agency_vaults DROP COLUMN addr;
ALTER TABLE agency_vaults DROP COLUMN namespace;
ALTER TABLE agency_vaults DROP COLUMN ca_pem;
