//go:build pgx

package store

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/leksuu/platform/internal/modules/backup/domain"
	"github.com/leksuu/platform/internal/modules/backup/usecase"
	"github.com/leksuu/platform/internal/shared/id"
)

type delayedDump struct {
	PGDump
	release chan struct{}
}

func (d delayedDump) Dump(ctx context.Context, w io.Writer) error {
	select {
	case <-d.release:
		return d.PGDump.Dump(ctx, w)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestFullDatabaseBackupRestoresAllSchemasSequencesAndLargeObjects(t *testing.T) {
	dsn := os.Getenv("LEKSUU_BACKUP_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("dedicated disposable backup database not configured")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Path != "/leksuu_backup_source" {
		t.Fatal("integration test requires the dedicated leksuu_backup_source database")
	}
	if _, err := exec.LookPath("pg_dump"); err != nil {
		t.Fatal("pg_dump is required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var actor string
	if err := pool.QueryRow(ctx, `INSERT INTO users(email,display_name) VALUES($1,'Backup fixture') RETURNING id::text`, id.New()+"@backup.invalid").Scan(&actor); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, actor)
	if _, err := pool.Exec(ctx, `CREATE SCHEMA backup_fixture; CREATE TABLE backup_fixture.private_rows(id bigserial PRIMARY KEY,value text); INSERT INTO backup_fixture.private_rows(value) VALUES('all schemas retained'); CREATE FUNCTION backup_fixture.add_one(n integer) RETURNS integer LANGUAGE SQL IMMUTABLE AS 'SELECT $1+1'`); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `DROP SCHEMA backup_fixture CASCADE`)
	var object uint32
	if err := pool.QueryRow(ctx, `SELECT lo_from_bytea(0,$1)`, []byte("large-object-fixture")).Scan(&object); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `SELECT lo_unlink($1)`, object)
	repo := NewPostgres(pool)
	release := make(chan struct{})
	svc := usecase.NewService(repo, delayedDump{PGDump{Binary: "pg_dump", DatabaseURL: dsn}, release}, t.TempDir(), time.Minute)
	defer svc.Close()
	job, err := svc.Create(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `DELETE FROM database_backups WHERE id=$1`, job.ID)
	other := &domain.Backup{ID: id.New(), Filename: "concurrent.dump"}
	if err := NewPostgres(pool).Begin(ctx, other, actor); !errors.Is(err, domain.ErrBusy) {
		t.Fatal("database-wide concurrency guard failed", err)
	}
	close(release)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		current, err := repo.Get(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == domain.Failed {
			t.Fatal("real pg_dump failed", current.ErrorCode)
		}
		if current.Status == domain.Ready {
			job = current
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if job.Status != domain.Ready {
		t.Fatal("backup did not finish")
	}
	_, file, err := svc.Open(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	archive := file.Name()
	file.Close()
	const restored = "leksuu_backup_restored"
	if _, err := pool.Exec(ctx, `DROP DATABASE IF EXISTS leksuu_backup_restored WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `CREATE DATABASE leksuu_backup_restored`); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `DROP DATABASE leksuu_backup_restored WITH (FORCE)`)
	restoreURL := *u
	restoreURL.Path = "/" + restored
	sanitized, password, err := dumpConnection(restoreURL.String())
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, "pg_restore", "--exit-on-error", "--no-owner", "--no-acl", "--dbname="+sanitized, archive)
	command.Env = append(os.Environ(), "PGPASSWORD="+password)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("restore failed: %v %s", err, output)
	}
	target, err := pgxpool.New(ctx, restoreURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	var value string
	var next, answer, versions int
	var blob []byte
	if err := target.QueryRow(ctx, `SELECT value FROM backup_fixture.private_rows`).Scan(&value); err != nil || value != "all schemas retained" {
		t.Fatal("non-public schema data lost", err)
	}
	if err := target.QueryRow(ctx, `SELECT nextval('backup_fixture.private_rows_id_seq'),backup_fixture.add_one(41),(SELECT count(*) FROM schema_migrations)`).Scan(&next, &answer, &versions); err != nil || next != 2 || answer != 42 || versions < 73 {
		t.Fatal("sequences/functions/schema history lost", next, answer, versions, err)
	}
	if err := target.QueryRow(ctx, `SELECT lo_get($1)`, object).Scan(&blob); err != nil || string(blob) != "large-object-fixture" {
		t.Fatal("large object lost", hex.EncodeToString(blob), err)
	}
	var preservedActor string
	if err := target.QueryRow(ctx, `SELECT id::text FROM users WHERE id=$1`, actor).Scan(&preservedActor); err != nil || preservedActor != actor {
		t.Fatal("public schema data lost", err)
	}
	stale := &domain.Backup{ID: id.New(), Filename: "stale.dump"}
	if err := repo.Begin(ctx, stale, actor); err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `DELETE FROM database_backups WHERE id=$1`, stale.ID)
	if _, err := pool.Exec(ctx, `UPDATE database_backups SET lease_until=now()-interval '1 second' WHERE id=$1`, stale.ID); err != nil {
		t.Fatal(err)
	}
	jobs, err := repo.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	recovered := false
	for _, item := range jobs {
		if strings.ReplaceAll(item.ID, "-", "") == strings.ReplaceAll(stale.ID, "-", "") {
			recovered = item.Status == domain.Failed && item.ErrorCode == "interrupted"
		}
	}
	if !recovered {
		t.Fatal("expired backup lease not recovered")
	}

	// A role that cannot read an application schema must fail closed instead
	// of offering a seemingly complete archive containing only public tables.
	limitedRole := "backup_limited_" + id.New()[:8]
	if _, err := pool.Exec(ctx, "CREATE ROLE "+limitedRole+" LOGIN PASSWORD 'test-backup-only'"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(ctx, "DROP OWNED BY "+limitedRole)
		_, _ = pool.Exec(ctx, "DROP ROLE "+limitedRole)
	}()
	if _, err := pool.Exec(ctx, "GRANT USAGE ON SCHEMA public TO "+limitedRole+"; GRANT SELECT ON ALL TABLES IN SCHEMA public TO "+limitedRole+"; GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO "+limitedRole); err != nil {
		t.Fatal(err)
	}
	restrictedURL := *u
	restrictedURL.User = url.UserPassword(limitedRole, "test-backup-only")
	restricted := usecase.NewService(repo, PGDump{Binary: "pg_dump", DatabaseURL: restrictedURL.String()}, t.TempDir(), time.Minute)
	defer restricted.Close()
	restrictedJob, err := restricted.Create(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(ctx, `DELETE FROM database_backups WHERE id=$1`, restrictedJob.ID)
	failed := false
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		current, _ := repo.Get(ctx, restrictedJob.ID)
		if current.Status == domain.Failed {
			failed = true
			break
		}
		if current.Status == domain.Ready {
			t.Fatal("restricted role produced a supposedly complete backup")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !failed {
		t.Fatal("restricted-role backup did not fail")
	}
	if _, _, err := restricted.Open(ctx, restrictedJob.ID); !errors.Is(err, domain.ErrNotReady) {
		t.Fatal("partial-scope backup is downloadable", err)
	}
}
