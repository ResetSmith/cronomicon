-- 1790 down. The address, namespace and CA bundle come back from
-- settings_json; the two AppRole tokens come back empty, as 2.5.5's pass left
-- them (a 2.5.5-to-2.5.7 binary reads credential_enc). An AWS connection has
-- no address here.
ALTER TABLE agency_vaults ADD COLUMN addr TEXT NOT NULL DEFAULT '';
ALTER TABLE agency_vaults ADD COLUMN namespace TEXT NOT NULL DEFAULT '';
ALTER TABLE agency_vaults ADD COLUMN role_id_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE agency_vaults ADD COLUMN secret_id_enc TEXT NOT NULL DEFAULT '';
ALTER TABLE agency_vaults ADD COLUMN ca_pem TEXT NOT NULL DEFAULT '';
UPDATE agency_vaults
   SET addr      = COALESCE(json_extract(settings_json, '$.addr'), ''),
       namespace = COALESCE(json_extract(settings_json, '$.namespace'), ''),
       ca_pem    = COALESCE(json_extract(settings_json, '$.caPem'), '')
 WHERE provider = 'hashicorp';
