-- Lossy: a built-in CA's private key goes with its row, and the hosts that
-- trust it then trust a CA nobody holds.
DROP TRIGGER IF EXISTS agency_ssh_cas_named_stays_matched;
DROP TRIGGER IF EXISTS agency_ssh_issuers_ca_matches_update;
DROP TRIGGER IF EXISTS agency_ssh_issuers_ca_matches_insert;
DROP TABLE IF EXISTS agency_ssh_issuers;
DROP TABLE IF EXISTS agency_ssh_cas;
