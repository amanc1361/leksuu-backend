-- Metadata only. Archives remain in a private persistent filesystem volume.
CREATE TABLE database_backups (
 id uuid PRIMARY KEY,
 filename text NOT NULL UNIQUE,
 created_by uuid REFERENCES users(id) ON DELETE SET NULL,
 status text NOT NULL CHECK (status IN ('running','ready','failed')),
 bytes bigint NOT NULL DEFAULT 0 CHECK (bytes>=0),
 sha256 text NOT NULL DEFAULT '',
 error_code text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 completed_at timestamptz,
 lease_until timestamptz
);
-- Prevent simultaneous full dumps across all API instances.
CREATE UNIQUE INDEX database_backups_one_running ON database_backups ((true)) WHERE status='running';
CREATE INDEX database_backups_created ON database_backups(created_at DESC);
