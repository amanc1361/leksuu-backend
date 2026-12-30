-- Development-only default admin so the panel is usable out of the box.
--   email:    admin@leksuu.app
--   password: leksuu-admin
--
-- SECURITY: this seed creates an account with a PUBLISHED password and the
-- admin role. It refuses to run unless the operator explicitly opts in for
-- this session, so it cannot be applied to production by accident:
--
--   psql "$DATABASE_URL" -c "SET leksuu.allow_seed_admin='true'" \
--        -f migrations/seeds/0002_admin_user.sql
--
-- For a real deployment do NOT use this seed. Create the first admin with
-- ADMIN_BOOTSTRAP=true + ADMIN_EMAILS=<your email> + ADMIN_PASSWORD=<12+ chars>
-- (see internal/platform/config). Registering/logging in with an admin email
-- grants nothing.
DO $$
BEGIN
  IF coalesce(current_setting('leksuu.allow_seed_admin', true), '') <> 'true' THEN
    RAISE EXCEPTION 'seed admin refused: set leksuu.allow_seed_admin=true for this session (development only)';
  END IF;
END $$;

BEGIN;

INSERT INTO users (id, email, password_hash, display_name, native_lang, target_lang, cefr_level, status)
VALUES (
  '00000000-0000-0000-0000-0000000000a0',
  'admin@leksuu.app',
  'pbkdf2_sha256$210000$WN6QkEQbNCiJlw5Ze7s7mw$5sHcPxjlweQT5rHhcKYfFjQHSvdpmxjL8HRTTjDl70U',
  'Leksuu Admin', 'fa', 'en', 'A1', 'active'
)
ON CONFLICT (email) DO NOTHING;

-- grant the admin role (role_id 3 = admin) to whichever row holds that email
INSERT INTO user_roles (user_id, role_id)
SELECT u.id, 3 FROM users u WHERE u.email = 'admin@leksuu.app'
ON CONFLICT (user_id, role_id) DO NOTHING;

COMMIT;
