-- 0071 — trigram indexes for the leading-wildcard ILIKE '%term%' searches
-- (admin user search, admin course search, vocab lemma search), which
-- otherwise sequential-scan as those tables grow. Plain CREATE INDEX (not
-- CONCURRENTLY) because the migration runner wraps each file in a
-- transaction; these tables are still small, which is exactly when this is
-- cheap. On a large production table, pre-create the same indexes
-- CONCURRENTLY by hand first — IF NOT EXISTS then makes this a no-op.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- users.email is citext; pg_trgm's operator class is for text, so index the
-- text expression the search query now uses (auth ListUsers: email::text
-- ILIKE — same case-insensitive match citext ILIKE performed).
CREATE INDEX IF NOT EXISTS idx_users_email_trgm
  ON users USING gin ((email::text) gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_users_display_name_trgm
  ON users USING gin (display_name gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_courses_title_trgm
  ON courses USING gin (title gin_trgm_ops);
CREATE INDEX IF NOT EXISTS idx_vocab_lemma_trgm
  ON vocabulary_items USING gin (lemma gin_trgm_ops);
