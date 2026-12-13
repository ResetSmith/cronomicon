-- 2.6.1 HO-17 (question 298): a repository records whose it is, GitLab's or
-- GitHub's. It decides which webhook route takes the repository's deliveries
-- (a delivery to the other is answered as a wrong secret is, question 292),
-- which address the repository's screen shows, whether rotating its webhook
-- secret updates the hook at GitLab (never at GitHub: the secret is typed into
-- GitHub's form), and the shape of a link to one of its files.
--
-- Chosen on the repository's form, pre-filled from its address: github.com is
-- GitHub's, any other host GitLab's (settings.RepoKindFromURL). Existing rows
-- are filled by the same rule. An agency's repository is named by an http or
-- https URL with no user in it (settings.CheckRepoURL), so its host is what
-- follows the scheme up to the next '/', ':' or the end. A GitHub Enterprise
-- host is GitLab's here, and its administrator changes it on the form.
ALTER TABLE git_repos ADD COLUMN kind TEXT NOT NULL DEFAULT 'gitlab' CHECK (kind IN ('gitlab', 'github'));

-- An address with a user in it ("https://github.com:x@host/...") names the
-- host after the '@', as Go's URL parser reads it: none is GitHub's here.
UPDATE git_repos SET kind = 'github'
 WHERE instr(url, '@') = 0
   AND (lower(trim(url)) IN ('https://github.com', 'http://github.com')
    OR lower(trim(url)) LIKE 'https://github.com/%'
    OR lower(trim(url)) LIKE 'http://github.com/%'
    OR lower(trim(url)) LIKE 'https://github.com:%'
    OR lower(trim(url)) LIKE 'http://github.com:%');
