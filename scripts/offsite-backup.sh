#!/bin/sh
# Offsite backup: fresh pg_dump + media volume -> S3-compatible storage
# (ArvanCloud or any S3 endpoint), with 7-daily / 4-weekly retention for dumps.
#
# Disabled/no-op (exit 0, one log line) until ALL of these are set:
#   BACKUP_S3_ENDPOINT BACKUP_S3_BUCKET BACKUP_S3_ACCESS_KEY BACKUP_S3_SECRET_KEY
# Optional: BACKUP_S3_REGION (us-east-1), BACKUP_S3_PREFIX (leksuu),
#   BACKUP_MEDIA_DIR (/data/media), BACKUP_KEEP_DAILY (7), BACKUP_KEEP_WEEKLY (4),
#   BACKUP_INTERVAL_SECONDS (0 = run once and exit; >0 = loop forever, used by
#   the compose `backup` profile), DATABASE_URL (required when enabled).
#
# Remote layout under <bucket>/<prefix>/:
#   db/daily/YYYY-MM-DD.dump     (pg_dump custom format, newest 7 kept)
#   db/weekly/YYYY-Www.dump      (copy of that week's dump, newest 4 kept)
#   media/...                    (rclone copy of the media volume; never
#                                 deletes remote files, so an accidental local
#                                 deletion cannot wipe the offsite copy)
# Restore instructions: docs/offsite-backup.md
set -eu

log() { echo "[offsite-backup] $(date -u +%FT%TZ) $*"; }

run_once() {
    if [ -z "${BACKUP_S3_ENDPOINT:-}" ] || [ -z "${BACKUP_S3_BUCKET:-}" ] \
        || [ -z "${BACKUP_S3_ACCESS_KEY:-}" ] || [ -z "${BACKUP_S3_SECRET_KEY:-}" ]; then
        log "disabled: BACKUP_S3_ENDPOINT/BUCKET/ACCESS_KEY/SECRET_KEY not all set; skipping (no-op)"
        return 0
    fi
    : "${DATABASE_URL:?DATABASE_URL must be set when offsite backup is enabled}"
    prefix="${BACKUP_S3_PREFIX:-leksuu}"
    media_dir="${BACKUP_MEDIA_DIR:-/data/media}"
    keep_daily="${BACKUP_KEEP_DAILY:-7}"
    keep_weekly="${BACKUP_KEEP_WEEKLY:-4}"

    # rclone remote defined purely from env: no config file, no credentials on disk.
    export RCLONE_CONFIG_OFFSITE_TYPE=s3
    export RCLONE_CONFIG_OFFSITE_PROVIDER=Other
    export RCLONE_CONFIG_OFFSITE_ENDPOINT="$BACKUP_S3_ENDPOINT"
    export RCLONE_CONFIG_OFFSITE_ACCESS_KEY_ID="$BACKUP_S3_ACCESS_KEY"
    export RCLONE_CONFIG_OFFSITE_SECRET_ACCESS_KEY="$BACKUP_S3_SECRET_KEY"
    export RCLONE_CONFIG_OFFSITE_REGION="${BACKUP_S3_REGION:-us-east-1}"
    remote="offsite:${BACKUP_S3_BUCKET}/${prefix}"

    day="$(date -u +%F)"
    week="$(date -u +%G-W%V)"
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' EXIT INT TERM

    log "pg_dump -> ${remote}/db/daily/${day}.dump"
    pg_dump --format=custom --no-owner --no-privileges \
        --file="${tmp}/${day}.dump" "$DATABASE_URL"
    # Sanity: refuse to upload an empty/truncated dump over a good backup.
    [ -s "${tmp}/${day}.dump" ] || { log "ERROR: pg_dump produced an empty file"; return 1; }
    rclone copyto "${tmp}/${day}.dump" "${remote}/db/daily/${day}.dump" --s3-no-check-bucket
    # Weekly copy: first run of each ISO week creates it; later runs leave it.
    if ! rclone lsf "${remote}/db/weekly/" --s3-no-check-bucket 2>/dev/null | grep -qx "${week}.dump"; then
        rclone copyto "${remote}/db/daily/${day}.dump" "${remote}/db/weekly/${week}.dump" --s3-no-check-bucket
        log "weekly snapshot created: db/weekly/${week}.dump"
    fi

    if [ -d "$media_dir" ]; then
        log "media copy ${media_dir} -> ${remote}/media/"
        rclone copy "$media_dir" "${remote}/media/" --s3-no-check-bucket --transfers 4 --checkers 8
    else
        log "WARNING: media dir ${media_dir} not found; skipping media copy"
    fi

    prune() { # $1 = remote subdir, $2 = keep newest N (names sort chronologically)
        list="${tmp}/prune-$1.list"
        mkdir -p "$(dirname "$list")"
        rclone lsf "${remote}/$1/" --s3-no-check-bucket >"$list" 2>/dev/null || return 0
        sort -o "$list" "$list"
        excess=$(( $(wc -l <"$list") - $2 ))
        [ "$excess" -gt 0 ] || return 0
        head -n "$excess" "$list" | while IFS= read -r f; do
            [ -n "$f" ] || continue
            log "retention: deleting $1/$f"
            rclone deletefile "${remote}/$1/$f" --s3-no-check-bucket
        done
    }
    prune "db/daily" "$keep_daily"
    prune "db/weekly" "$keep_weekly"
    rm -rf "$tmp"
    trap - EXIT INT TERM
    log "done"
}

interval="${BACKUP_INTERVAL_SECONDS:-0}"
if [ "$interval" -gt 0 ] 2>/dev/null; then
    while true; do
        run_once || log "ERROR: backup run failed; will retry next interval"
        log "sleeping ${interval}s until next run"
        sleep "$interval"
    done
else
    run_once
fi
