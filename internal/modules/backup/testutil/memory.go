// Package testutil provides a concurrency-safe backup metadata fake for tests.
// Production always uses the persistent PostgreSQL repository.
package testutil

import (
	"context"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/backup/domain"
)

type Repository struct {
	mu   sync.Mutex
	jobs map[string]domain.Backup
}

func NewRepository() *Repository { return &Repository{jobs: map[string]domain.Backup{}} }
func (r *Repository) Begin(_ context.Context, b *domain.Backup, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, job := range r.jobs {
		if job.Status == domain.Running {
			return domain.ErrBusy
		}
	}
	r.jobs[b.ID] = *b
	return nil
}
func (r *Repository) List(_ context.Context) ([]domain.Backup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	jobs := []domain.Backup{}
	for _, job := range r.jobs {
		jobs = append(jobs, job)
	}
	return jobs, nil
}
func (r *Repository) Get(_ context.Context, id string) (*domain.Backup, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	job, ok := r.jobs[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return &job, nil
}
func (r *Repository) Heartbeat(context.Context, string) error { return nil }
func (r *Repository) Complete(_ context.Context, id string, size int64, sha string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	job := r.jobs[id]
	now := time.Now()
	job.Status = domain.Ready
	job.Bytes = size
	job.SHA256 = sha
	job.CompletedAt = &now
	r.jobs[id] = job
	return nil
}
func (r *Repository) Fail(_ context.Context, id, code string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	job := r.jobs[id]
	job.Status = domain.Failed
	job.ErrorCode = code
	r.jobs[id] = job
	return nil
}
