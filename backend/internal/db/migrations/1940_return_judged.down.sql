-- Lossy: what each return mark was judged on is dropped (the marks stay).
ALTER TABLE definition_moves DROP COLUMN judged_digest;
