-- 1730_job_vault_passwords: the names go. Lossy: a job's named Ansible Vault
-- passwords are lost (the secrets themselves are untouched).
ALTER TABLE jobs DROP COLUMN vault_passwords_json;
