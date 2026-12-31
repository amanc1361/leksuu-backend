# ---- build stage: compile the API and migrator with the PostgreSQL adapter ----
FROM golang:1.26-alpine AS build
WORKDIR /src
RUN apk add --no-cache git
# GOPROXY is overridable for restricted networks (e.g. an Iranian Go proxy):
#   docker compose build --build-arg GOPROXY=https://goproxy.cn,direct
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY} CGO_ENABLED=0 GOOS=linux
# Dependencies first: this layer is cached until go.mod/go.sum change, so a
# normal source-only change neither re-downloads modules nor recompiles them.
# go.sum is committed and the build is readonly: NO `go mod tidy` at build
# time (it made builds non-reproducible and could silently change versions).
# If this step fails, run `go mod tidy` locally and commit go.mod/go.sum.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
# Production includes the pgx and S3 adapters. If S3_BUCKET is empty the app
# still falls back to local disk, so the same image works in development too.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -tags pgx,s3 -trimpath -ldflags="-s -w" -o /out/api ./cmd/api && \
    go build -tags pgx -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate

# ---- runtime stage: minimal, non-root ----
FROM alpine:3.22 AS runtime
RUN apk add --no-cache ca-certificates tzdata postgresql17-client && adduser -D -u 10001 app
# Writable data directories owned by the runtime user. A fresh named volume
# mounted on /data/media copies this ownership, so uploads work on a clean
# install; /app holds the default recordings scratch directory.
RUN mkdir -p /data/media /data/backups /app/recordings-tmp && chown -R app:app /data/media /data/backups /app
WORKDIR /app
COPY --from=build /out/api /out/migrate /usr/local/bin/
COPY migrations ./migrations
USER app
EXPOSE 8080
# busybox wget is part of the alpine base; compose also sets this healthcheck.
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD wget -q -O /dev/null http://127.0.0.1:8080/healthz || exit 1
# Both binaries are on PATH; compose overrides this for the one-shot migrate job.
CMD ["api"]
