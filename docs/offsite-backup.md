# Offsite backup (pg_dump + media → S3-compatible storage)

The on-host `database-backups` volume dies with the host disk. This adds an
offsite copy: a fresh `pg_dump` (custom format) plus the media volume, synced
to S3-compatible object storage (ArvanCloud) by `scripts/offsite-backup.sh`
running in the small `Dockerfile.backup` image (Alpine + `postgresql17-client`
+ rclone; rclone over aws-cli because it is one static binary, configured
purely from env vars, no Python).

**Disabled by default.** Without credentials the script logs one line and
exits 0 (no-op), so enabling the compose profile early is safe.

## Enable (operator)

1. Create a **private** bucket in ArvanCloud (or any S3 provider) dedicated to
   backups — not the public/media bucket — and an access key scoped to it.
2. Set in the production `.env` next to `docker-compose.yml`:
   ```
   BACKUP_S3_ENDPOINT=https://s3.ir-thr-at1.arvanstorage.ir   # your region's endpoint
   BACKUP_S3_BUCKET=<backup-bucket>
   BACKUP_S3_ACCESS_KEY=...
   BACKUP_S3_SECRET_KEY=...
   # optional: BACKUP_S3_REGION=us-east-1  BACKUP_S3_PREFIX=leksuu
   ```
3. Start it (runs immediately, then daily):
   ```
   docker compose --profile backup up -d --build offsite-backup
   docker compose logs -f offsite-backup   # expect "done", not "disabled"
   ```
   Manual one-shot run any time:
   ```
   docker compose --profile backup run --rm -e BACKUP_INTERVAL_SECONDS=0 offsite-backup
   ```

## What is kept

Under `<bucket>/<prefix>/` (default prefix `leksuu`):

| Path | Contents | Retention |
|---|---|---|
| `db/daily/YYYY-MM-DD.dump` | daily `pg_dump -Fc` | newest **7** |
| `db/weekly/YYYY-Www.dump` | first dump of each ISO week | newest **4** |
| `media/...` | copy of the `mediadata` volume | never deleted remotely (`rclone copy`, not `sync`, so a local deletion cannot wipe the offsite copy) |

Retention is enforced by the script after each successful upload
(`BACKUP_KEEP_DAILY` / `BACKUP_KEEP_WEEKLY` override the counts). The dump is
refused if empty. Note: media objects deleted locally accumulate offsite —
prune manually once or twice a year if the bucket grows.

## Restore (do a drill once, then yearly)

1. Download the dump you want, e.g. with rclone on any machine:
   ```
   rclone copyto offsite:<bucket>/leksuu/db/daily/2026-12-30.dump ./restore.dump
   ```
   (configure the `offsite` remote with the same endpoint/keys, or download
   from the provider panel).
2. Restore into a **scratch** database first and check row counts before
   touching production:
   ```
   docker compose exec db createdb -U postgres leksuu_restore_check
   docker compose exec -T db pg_restore -U postgres -d leksuu_restore_check --no-owner < restore.dump
   docker compose exec db psql -U postgres -d leksuu_restore_check -c '\dt'
   docker compose exec db dropdb -U postgres leksuu_restore_check
   ```
3. Real disaster restore: stop `api`/`media-worker`, restore into `leksuu`
   (`pg_restore --clean --if-exists`), restore media by copying
   `<prefix>/media/` back into the `mediadata` volume
   (`rclone copy offsite:<bucket>/leksuu/media/ /data/media/` from a
   container with the volume mounted), then start the stack and run the
   `migrate` job.

## Limits

- Daily granularity: up to 24 h of DB writes can be lost. If that becomes
  unacceptable, shorten `BACKUP_INTERVAL_SECONDS` (dumps are dated, so
  sub-daily runs overwrite the same day's file) or move to WAL archiving.
- The backup key can read everything: keep it only in the server `.env`,
  never in git. Rotate it if the host is compromised.
