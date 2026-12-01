-- 1750_delivery_rule (2.5.7 RK2: RK-6, RK-9, RK-10, RK-12).
--
-- The columns the claim's delivery rule reads. Written by nothing yet: the
-- agent reports its storage and features from protocol 15 (RK3), the agency
-- switch gets its route in RK3, file delivery is written from RK5. Every value
-- here is the old behaviour until then.

-- Where an agent writes delivered keys and secret files: 'memory' (a tmpfs or
-- ramfs) or 'disk'. NULL is an agent that has not reported, which the claim
-- reads as disk (RK-10).
ALTER TABLE runners ADD COLUMN secret_storage TEXT CHECK (secret_storage IN ('memory', 'disk'));

-- The abilities an agent declares within protocol 15 (RK-9): a JSON list of
-- names. 2.5.7 gates nothing on it.
ALTER TABLE runners ADD COLUMN features TEXT NOT NULL DEFAULT '[]';

-- An agency's "Refuse runners without memory-backed storage" (RK-10, question
-- 233). The installation's override is the settings row
-- runners.refuseDiskStorage; the effective rule is the override OR this.
ALTER TABLE agencies ADD COLUMN refuse_disk_storage INTEGER NOT NULL DEFAULT 0
  CHECK (refuse_disk_storage IN (0, 1));

-- A secret binding delivered as a file rather than an environment variable
-- (RK-12). Secrets only; offered for Ansible and Terraform from RK5.
ALTER TABLE reference_bindings ADD COLUMN delivery TEXT NOT NULL DEFAULT 'env'
  CHECK (delivery IN ('env', 'file'));
