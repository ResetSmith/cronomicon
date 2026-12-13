-- Lossy: a repository's kind is forgotten (before 2.6.1 every repository was
-- treated as GitLab's).
ALTER TABLE git_repos DROP COLUMN kind;
