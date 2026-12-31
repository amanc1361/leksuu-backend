# Infrastructure operations (single Docker host)

What changed in `docker-compose.yml` / Dockerfiles, and what the operator
still has to apply on the host. The frontend and caddy containers are **not**
defined in this repo's compose (they live in the host's platform setup), so
their pieces below are snippets to merge there.

## Compose (this repo) — applies on next `docker compose up -d`

- `restart: unless-stopped` on db, redis, api, media-worker, offsite-backup.
  `migrate` deliberately stays `restart: "no"` (one-shot job).
- Log rotation everywhere: json-file `max-size: 10m`, `max-file: 3`
  (shared `x-logging` anchor). Existing containers pick this up only when
  recreated (`docker compose up -d` recreates on config change).
- Resource limits (env-overridable memory; retune to the real host size —
  defaults assume the media worker is the biggest consumer):

  | service | mem | cpus | override |
  |---|---|---|---|
  | media-worker | 3g | 2.0 | `MEDIA_WORKER_MEM_LIMIT` |
  | db | 1g | 1.0 | `DB_MEM_LIMIT` (+ `DB_SHARED_BUFFERS`, default 256MB) |
  | api | 512m | 1.0 | `API_MEM_LIMIT` |
  | redis | 256m | 0.5 | `REDIS_MEM_LIMIT` / `REDIS_MAXMEMORY` (192mb) |
  | migrate / offsite-backup | 256m / 512m | 0.5 | `MIGRATE_MEM_LIMIT` / `BACKUP_MEM_LIMIT` |

  If the host has much more RAM, raise media-worker/db first. Watch for OOM
  kills after deploying (`docker inspect -f '{{.State.OOMKilled}}' <name>`,
  `dmesg | grep -i oom`) — a too-tight worker cap kills media jobs.
- Redis: `--maxmemory 192mb --maxmemory-policy allkeys-lru --appendonly yes`
  on a new `redisdata` volume (cache semantics; no irreplaceable state).
- API healthcheck: `wget /healthz` every 30 s (also baked into the image).
- Offsite backup service behind the `backup` profile — see
  `docs/offsite-backup.md`. Inert until `BACKUP_S3_*` are set.

## Frontend container (host platform compose — operator merges this)

The frontend image now carries its own HEALTHCHECK (non-5xx on `/`). Add the
same restart/logging/limits treatment wherever the frontend service is
defined on the host:

```yaml
  frontend:
    # ... existing build/image/ports/env unchanged ...
    restart: unless-stopped
    logging: {driver: json-file, options: {max-size: "10m", max-file: "3"}}
    mem_limit: 512m
    cpus: 1.0
    healthcheck:
      test: ["CMD", "node", "-e", "fetch('http://127.0.0.1:3000/').then(r=>process.exit(r.status<500?0:1)).catch(()=>process.exit(1))"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 20s
```

Apply the same `restart` + `logging` lines to the caddy and localization
containers if they lack them (localization compose already has restart +
limits; it has no log rotation).

## Caddy (operator action)

`Caddyfile` in the repo root is the versioned edge config (gzip/zstd,
immutable cache for `/_next/static/*` and for media **only when the API set
no Cache-Control of its own** — protected media stays private/no-store,
security headers mirroring the API's). It does nothing until the production
caddy container is pointed at it; the exact mount/validate/reload commands
and the upstream-name caveat are in the header comment of the `Caddyfile`.
Keep the previously-live config as a backup file for instant rollback, and
diff it against the repo version before reloading — any route that exists
only on the server must be merged into the repo file first.

## Image builds

- Backend: `go.mod`/`go.sum` copied and `go mod download` cached before the
  source copy; no `go mod tidy` at build time (readonly, reproducible).
  Source-only rebuilds should now take seconds-to-a-minute. If the build
  fails on a missing go.sum entry, run `go mod tidy` locally and commit.
- Frontend: explicit COPY list (host `node_modules`/`.next` can no longer
  pollute the builder), standalone output pruned of cache/source maps,
  npm/corepack stripped from the runtime. Expected ~280–330 MB (was 736 MB);
  confirm with `docker images` after the first clean build — if it is still
  far above that, inspect the standalone trace
  (`du -sh .next/standalone/node_modules/*`) before shipping.
- Neither image was built in the review environment (no Docker there);
  first production build is the verification step for both.
