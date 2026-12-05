//go:build pgx

package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/leksuu/platform/internal/modules/backup/domain"
)

type Postgres struct{ pool *pgxpool.Pool }

func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

const expireBackups = `UPDATE database_backups SET status='failed',error_code='interrupted',completed_at=now(),lease_until=NULL WHERE status='running' AND lease_until<now()`
const backupFields = `id::text,filename,status,bytes,sha256,error_code,created_at,completed_at`

func scanBackup(row pgx.Row) (*domain.Backup, error) {
	var job domain.Backup
	err := row.Scan(&job.ID, &job.Filename, &job.Status, &job.Bytes, &job.SHA256, &job.ErrorCode, &job.CreatedAt, &job.CompletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	return &job, err
}

func (p *Postgres) Begin(ctx context.Context, job *domain.Backup, actor string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(ctx, expireBackups); err != nil {
		return err
	}
	created, err := scanBackup(tx.QueryRow(ctx, `INSERT INTO database_backups(id,filename,created_by,status,lease_until) VALUES($1,$2,$3,'running',now()+interval '2 minutes') RETURNING `+backupFields, job.ID, job.Filename, actor))
	if err != nil {
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23505" {
			return domain.ErrBusy
		}
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	*job = *created
	return nil
}
func (p *Postgres) List(ctx context.Context) ([]domain.Backup, error) {
	if _, err := p.pool.Exec(ctx, expireBackups); err != nil {
		return nil, err
	}
	rows, err := p.pool.Query(ctx, `SELECT `+backupFields+` FROM database_backups ORDER BY created_at DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []domain.Backup{}
	for rows.Next() {
		job, err := scanBackup(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, *job)
	}
	return jobs, rows.Err()
}
func (p *Postgres) Get(ctx context.Context, id string) (*domain.Backup, error) {
	return scanBackup(p.pool.QueryRow(ctx, `SELECT `+backupFields+` FROM database_backups WHERE id=$1`, id))
}
func (p *Postgres) Heartbeat(ctx context.Context, id string) error {
	result, err := p.pool.Exec(ctx, `UPDATE database_backups SET lease_until=now()+interval '2 minutes' WHERE id=$1 AND status='running' AND lease_until>=now()`, id)
	if err == nil && result.RowsAffected() != 1 {
		return domain.ErrNotReady
	}
	return err
}
func (p *Postgres) Complete(ctx context.Context, id string, size int64, sha string) error {
	result, err := p.pool.Exec(ctx, `UPDATE database_backups SET status='ready',bytes=$2,sha256=$3,completed_at=now(),lease_until=NULL WHERE id=$1 AND status='running' AND lease_until>=now()`, id, size, sha)
	if err == nil && result.RowsAffected() != 1 {
		return domain.ErrNotReady
	}
	return err
}
func (p *Postgres) Fail(ctx context.Context, id, code string) error {
	_, err := p.pool.Exec(ctx, `UPDATE database_backups SET status='failed',error_code=$2,completed_at=now(),lease_until=NULL WHERE id=$1 AND status='running'`, id, code)
	return err
}
