package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/backup/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/id"
)

// Repository reserves a single database-wide running backup and maintains a
// lease so a killed API cannot leave backup creation blocked indefinitely.
type Repository interface {
	Begin(context.Context, *domain.Backup, string) error
	List(context.Context) ([]domain.Backup, error)
	Get(context.Context, string) (*domain.Backup, error)
	Heartbeat(context.Context, string) error
	Complete(context.Context, string, int64, string) error
	Fail(context.Context, string, string) error
}

type Dumper interface {
	Available() bool
	Dump(context.Context, io.Writer) error
}

type Service struct {
	repo    Repository
	dumper  Dumper
	dir     string
	timeout time.Duration
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	closed  bool
	wg      sync.WaitGroup
}

func NewService(repo Repository, dumper Dumper, dir string, timeout time.Duration) *Service {
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{repo: repo, dumper: dumper, dir: dir, timeout: timeout, ctx: ctx, cancel: cancel}
}

func (s *Service) Available() bool {
	return s != nil && s.repo != nil && s.dumper != nil && s.dumper.Available()
}

func (s *Service) Create(ctx context.Context, actor string) (*domain.Backup, error) {
	if !s.Available() {
		return nil, domain.ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, domain.ErrUnavailable
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, domain.ErrUnavailable
	}
	if err := os.Chmod(s.dir, 0700); err != nil {
		return nil, domain.ErrUnavailable
	}
	now := time.Now().UTC()
	identity := id.New()
	job := &domain.Backup{ID: identity, Filename: fmt.Sprintf("leksuu-database-%s-%s.dump", now.Format("20060102-150405"), identity[:12]), Status: domain.Running, CreatedAt: now}
	if err := s.repo.Begin(ctx, job, actor); err != nil {
		return nil, err
	}
	// The job's context belongs to the service, not the creation HTTP request.
	s.wg.Add(1)
	go func() { defer s.wg.Done(); s.run(*job) }()
	return job, nil
}

func (s *Service) run(job domain.Backup) {
	ctx, cancel := context.WithTimeout(s.ctx, s.timeout)
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				touchCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				err := s.repo.Heartbeat(touchCtx, job.ID)
				stop()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	tmp := filepath.Join(s.dir, job.ID+".part")
	final := filepath.Join(s.dir, job.ID+".dump")
	var size int64
	var digest string
	err := func() error {
		file, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return err
		}
		defer file.Close()
		hash := sha256.New()
		if err = s.dumper.Dump(ctx, io.MultiWriter(file, hash)); err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		info, err := file.Stat()
		if err != nil {
			return err
		}
		size = info.Size()
		header := make([]byte, 5)
		if _, err = file.ReadAt(header, 0); err != nil || string(header) != "PGDMP" {
			return errors.New("invalid PostgreSQL custom archive")
		}
		if err = file.Sync(); err != nil {
			return err
		}
		if err = file.Close(); err != nil {
			return err
		}
		if err = os.Rename(tmp, final); err != nil {
			return err
		}
		digest = hex.EncodeToString(hash.Sum(nil))
		return nil
	}()
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	cancel()
	<-heartbeatDone
	persist, stop := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
	defer stop()
	if err == nil {
		if s.repo.Complete(persist, job.ID, size, digest) == nil {
			return
		}
	}
	// Only complete, durably recorded files can ever be downloaded.
	_ = os.Remove(tmp)
	_ = os.Remove(final)
	code := "failed"
	if timedOut {
		code = "timeout"
	} else if s.ctx.Err() != nil {
		code = "interrupted"
	}
	_ = s.repo.Fail(persist, job.ID, code)
}

func (s *Service) List(ctx context.Context) ([]domain.Backup, error) {
	if s == nil || s.repo == nil {
		return nil, domain.ErrUnavailable
	}
	jobs, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	for i := range jobs {
		if jobs[i].Status == domain.Failed && domain.ValidID(jobs[i].ID) {
			_ = os.Remove(filepath.Join(s.dir, jobs[i].ID+".part"))
		}
		if jobs[i].Status == domain.Ready && domain.ValidID(jobs[i].ID) {
			if _, err := os.Stat(filepath.Join(s.dir, jobs[i].ID+".dump")); err != nil {
				jobs[i].Status = domain.Failed
				jobs[i].ErrorCode = "missing"
			}
		}
	}
	return jobs, nil
}

func (s *Service) Open(ctx context.Context, identity string) (*domain.Backup, *os.File, error) {
	if !domain.ValidID(identity) {
		return nil, nil, apperr.ErrBadRequest
	}
	if s == nil || s.repo == nil {
		return nil, nil, domain.ErrUnavailable
	}
	job, err := s.repo.Get(ctx, identity)
	if err != nil {
		return nil, nil, err
	}
	if !domain.ValidID(job.ID) {
		return nil, nil, domain.ErrNotFound
	}
	if job.Status != domain.Ready {
		return nil, nil, domain.ErrNotReady
	}
	file, err := os.Open(filepath.Join(s.dir, job.ID+".dump"))
	if err != nil {
		return nil, nil, domain.ErrNotFound
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != job.Bytes {
		file.Close()
		return nil, nil, domain.ErrNotFound
	}
	return job, file, nil
}

func (s *Service) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
}
