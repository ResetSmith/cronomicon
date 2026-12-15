-- 2.6.1 HO-13 (question 293): a repository's bot name and email go. They were
-- who a publish committed as (migration 060), and nothing has committed since
-- 2.6.0 (Cronomicon never pushes). The API no longer has them; a write that
-- still sends botName or botEmail has the keys ignored. No trigger, index or
-- rebuild names the columns.
ALTER TABLE git_repos DROP COLUMN bot_name;
ALTER TABLE git_repos DROP COLUMN bot_email;
