-- 2.6.0 DS4 (question 278): assignment by commit (2.5.0 C10) is replaced by
-- Download files, which records nothing and follows nothing. The record of
-- past assignments (1580) goes with it: it existed to say "an update is
-- available", which nothing says any more. The files an assignment committed
-- stay in the agencies' repositories, with the metadata.origin they carry
-- (sync goes on accepting the key and ignoring it).
DROP TABLE assignment_files;
DROP TABLE assignments;

-- The notice nothing will reconcile again.
UPDATE notices SET resolved_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
 WHERE kind = 'assignment_update_available' AND resolved_at IS NULL;
