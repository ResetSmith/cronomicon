-- 1780_ssh_certificate_authorities (2.5.8 SC1: SC-2, SC-3).
--
-- agency_ssh_cas: every SSH certificate authority an agency's hosts may trust,
-- one row per CA key. A built-in CA (issuer 'builtin') holds its private key
-- here, sealed under the KEK and bound to its row from birth
-- (secrets.RowBinding("agency_ssh_cas", id), seal_format 2): the four envelope
-- columns are named as in secrets and ssh_credentials, so rewrap-secrets
-- rewraps it with the same loop. There is no reveal and no export of the
-- private key, by any route. A store's CA (issuer 'hashicorp', SC2) is
-- recorded here by its public key only, so "which CA keys do this agency's
-- hosts trust" is one list for both kinds. A retired built-in CA's private
-- key is wiped later (key_wiped_at, SC5); its public key and fingerprint stay
-- for the issuance ledger.
--
-- state is set only by the transaction that moves the issuer slots
-- (agency_ssh_issuers): the slot is the one record of active and next.
--
-- algorithm is read from the public key (sshca.AlgorithmOf): ed25519,
-- ecdsa-p256, ecdsa-p384, ecdsa-p521 or rsa-<bits>. It has no CHECK: a store's
-- CA may be of a type the built-in issuer does not make (SC-6).
--
-- Deleted with its agency (an agency is deleted only when empty). The
-- administration has none (CHECK): it runs nothing (2.5.3 CA1) and has no
-- installation CA (O6).
CREATE TABLE agency_ssh_cas (
    id            TEXT PRIMARY KEY,
    agency_id     TEXT NOT NULL REFERENCES agencies(id) ON DELETE CASCADE CHECK (agency_id <> 'global'),
    issuer        TEXT NOT NULL CHECK (issuer IN ('builtin', 'hashicorp')),
    state         TEXT NOT NULL CHECK (state IN ('active', 'next', 'retired')),
    algorithm     TEXT NOT NULL,
    public_key    TEXT NOT NULL,
    fingerprint   TEXT NOT NULL,
    ciphertext    BLOB,
    nonce         BLOB,
    wrapped_dek   BLOB,
    kek_version   INTEGER,
    seal_format   INTEGER,
    created_by    TEXT NOT NULL,
    created_at    TEXT NOT NULL,
    retired_by    TEXT,
    retired_at    TEXT,
    key_wiped_at  TEXT,
    -- The envelope is whole or absent.
    CHECK ((ciphertext IS NULL) = (nonce IS NULL)
       AND (ciphertext IS NULL) = (wrapped_dek IS NULL)
       AND (ciphertext IS NULL) = (kek_version IS NULL)
       AND (ciphertext IS NULL) = (seal_format IS NULL)),
    -- Bound from birth: nothing here was ever sealed unbound.
    CHECK (seal_format IS NULL OR seal_format = 2),
    -- A store's CA never has a private key here.
    CHECK (issuer = 'builtin' OR ciphertext IS NULL),
    -- A built-in CA that signs (active or next) has its key; only a retired
    -- one may have lost it.
    CHECK (issuer <> 'builtin' OR state = 'retired' OR ciphertext IS NOT NULL),
    CHECK ((key_wiped_at IS NULL) OR (ciphertext IS NULL AND state = 'retired'))
);
CREATE UNIQUE INDEX agency_ssh_cas_fingerprint ON agency_ssh_cas(agency_id, fingerprint);

-- agency_ssh_issuers: who signs for an agency, one row per slot (SC-2). No
-- 'active' row means certificates are off for the agency. A 'next' row exists
-- only during a rotation or a change of issuer, and may be of another kind
-- than the active one; the switch (SC5) makes it the active row in one
-- transaction. Each row names its CA (ca_id): for a built-in issuer the CA it
-- signs with, for a store issuer the CA public key Test signing recorded
-- (SC-6), which every certificate's signature key is compared with.
--
-- max_validity_seconds is the agency's maximum validity, kept on the active
-- row and applying to both (question 238: one hour unless the agency says
-- otherwise). settings_json is the issuer's own (a store issuer's mount and
-- role, SC2; '{}' for the built-in).
CREATE TABLE agency_ssh_issuers (
    agency_id            TEXT NOT NULL REFERENCES agencies(id) ON DELETE CASCADE CHECK (agency_id <> 'global'),
    slot                 TEXT NOT NULL CHECK (slot IN ('active', 'next')),
    issuer               TEXT NOT NULL CHECK (issuer IN ('builtin', 'hashicorp')),
    ca_id                TEXT NOT NULL REFERENCES agency_ssh_cas(id),
    settings_json        TEXT NOT NULL DEFAULT '{}',
    max_validity_seconds INTEGER CHECK (max_validity_seconds IS NULL OR max_validity_seconds >= 60),
    created_by           TEXT NOT NULL,
    created_at           TEXT NOT NULL,
    last_modified_by     TEXT NOT NULL,
    last_modified_at     TEXT NOT NULL,
    PRIMARY KEY (agency_id, slot),
    CHECK ((slot = 'active') = (max_validity_seconds IS NOT NULL))
);
CREATE UNIQUE INDEX agency_ssh_issuers_ca ON agency_ssh_issuers(ca_id);

-- A slot names a CA of its own agency and of its own kind, in the slot's
-- state. The writers keep this; the triggers make a slip fail loudly rather
-- than sign with another agency's CA.
CREATE TRIGGER agency_ssh_issuers_ca_matches_insert
BEFORE INSERT ON agency_ssh_issuers
WHEN NOT EXISTS (SELECT 1 FROM agency_ssh_cas c
                  WHERE c.id = NEW.ca_id AND c.agency_id = NEW.agency_id
                    AND c.issuer = NEW.issuer AND c.state = NEW.slot)
BEGIN
    SELECT RAISE(ABORT, 'ssh_issuer_ca_mismatch: an issuer slot must name a CA of its own agency, kind and state');
END;

CREATE TRIGGER agency_ssh_issuers_ca_matches_update
BEFORE UPDATE ON agency_ssh_issuers
WHEN NOT EXISTS (SELECT 1 FROM agency_ssh_cas c
                  WHERE c.id = NEW.ca_id AND c.agency_id = NEW.agency_id
                    AND c.issuer = NEW.issuer AND c.state = NEW.slot)
BEGIN
    SELECT RAISE(ABORT, 'ssh_issuer_ca_mismatch: an issuer slot must name a CA of its own agency, kind and state');
END;

-- The same rule from the CA's side (the review of 2026-12-07, finding 9): a
-- CA a slot names keeps the slot's agency, kind and state. So a switch (SC5)
-- runs in this order: delete the next row, set the next CA active, point the
-- active row at it, then retire the old CA (no longer named by then).
CREATE TRIGGER agency_ssh_cas_named_stays_matched
BEFORE UPDATE OF state, agency_id, issuer ON agency_ssh_cas
WHEN EXISTS (SELECT 1 FROM agency_ssh_issuers i
              WHERE i.ca_id = NEW.id
                AND (i.agency_id <> NEW.agency_id OR i.issuer <> NEW.issuer OR i.slot <> NEW.state))
BEGIN
    SELECT RAISE(ABORT, 'ssh_issuer_ca_mismatch: a CA an issuer slot names keeps that slot''s agency, kind and state');
END;
