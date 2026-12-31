-- 0071 down — drop the trigram search indexes. The pg_trgm extension is
-- left installed: dropping it could break anything else that adopted it,
-- and an unused extension costs nothing.
DROP INDEX IF EXISTS idx_vocab_lemma_trgm;
DROP INDEX IF EXISTS idx_courses_title_trgm;
DROP INDEX IF EXISTS idx_users_display_name_trgm;
DROP INDEX IF EXISTS idx_users_email_trgm;
