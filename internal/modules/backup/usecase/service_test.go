package usecase_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/backup/domain"
	"github.com/leksuu/platform/internal/modules/backup/testutil"
	"github.com/leksuu/platform/internal/modules/backup/usecase"
)

type dumperFunc func(context.Context, io.Writer) error

func (d dumperFunc) Available() bool                             { return true }
func (d dumperFunc) Dump(ctx context.Context, w io.Writer) error { return d(ctx, w) }

func waitStatus(t *testing.T, repo *testutil.Repository, id, status string) *domain.Backup {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		job, err := repo.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == status {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("backup did not reach status", status)
	return nil
}

func TestBackupSurvivesCreationRequestAndPublishesOnlyCompleteArchive(t *testing.T) {
	repo := testutil.NewRepository()
	dir := t.TempDir()
	release := make(chan struct{})
	payload := []byte("PGDMP-complete-database")
	svc := usecase.NewService(repo, dumperFunc(func(ctx context.Context, w io.Writer) error {
		select {
		case <-release:
			_, err := w.Write(payload)
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}), dir, time.Minute)
	defer svc.Close()
	ctx, cancel := context.WithCancel(context.Background())
	job, err := svc.Create(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, _, err := svc.Open(context.Background(), job.ID); !errors.Is(err, domain.ErrNotReady) {
		t.Fatal("download allowed before completion", err)
	}
	if _, err := svc.Create(context.Background(), "admin"); !errors.Is(err, domain.ErrBusy) {
		t.Fatal("allowed simultaneous dump", err)
	}
	close(release)
	complete := waitStatus(t, repo, job.ID, domain.Ready)
	hash := sha256.Sum256(payload)
	if complete.SHA256 != hex.EncodeToString(hash[:]) || complete.Bytes != int64(len(payload)) {
		t.Fatal("incorrect archive integrity metadata", complete)
	}
	_, file, err := svc.Open(context.Background(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	data, _ := io.ReadAll(file)
	if string(data) != string(payload) {
		t.Fatal("download changed bytes")
	}
	info, _ := file.Stat()
	if info.Mode().Perm() != 0600 {
		t.Fatal("backup file is not private", info.Mode())
	}
	directory, _ := os.Stat(dir)
	if directory.Mode().Perm() != 0700 {
		t.Fatal("backup directory is not private", directory.Mode())
	}
	if _, _, err := svc.Open(context.Background(), "../../outside"); err == nil {
		t.Fatal("accepted path traversal")
	}
	if _, err := os.Stat(filepath.Join(dir, job.ID+".part")); !os.IsNotExist(err) {
		t.Fatal("partial file remains")
	}
}

func TestFailedOrCancelledBackupNeverExposesPartialFile(t *testing.T) {
	for _, kind := range []string{"failed", "invalid", "interrupted", "timeout"} {
		t.Run(kind, func(t *testing.T) {
			repo := testutil.NewRepository()
			dir := t.TempDir()
			dumper := dumperFunc(func(ctx context.Context, w io.Writer) error {
				if kind == "invalid" {
					_, err := io.WriteString(w, "not an archive")
					return err
				}
				_, _ = io.WriteString(w, "PGDMP-partial")
				if kind == "failed" {
					return errors.New("simulated pg_dump failure")
				}
				<-ctx.Done()
				return ctx.Err()
			})
			timeout := time.Minute
			if kind == "timeout" {
				timeout = 20 * time.Millisecond
			}
			svc := usecase.NewService(repo, dumper, dir, timeout)
			defer svc.Close()
			job, err := svc.Create(context.Background(), "admin")
			if err != nil {
				t.Fatal(err)
			}
			if kind == "interrupted" {
				svc.Close()
			}
			failure := waitStatus(t, repo, job.ID, domain.Failed)
			if (kind == "timeout" || kind == "interrupted") && failure.ErrorCode != kind {
				t.Fatal("incorrect failure state", failure)
			}
			if _, _, err := svc.Open(context.Background(), job.ID); !errors.Is(err, domain.ErrNotReady) {
				t.Fatal("failed file is downloadable", err)
			}
			files, _ := os.ReadDir(dir)
			if len(files) != 0 {
				t.Fatal("partial archive remains", files)
			}
		})
	}
}
