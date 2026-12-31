package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/recording/domain"
	"github.com/leksuu/platform/internal/modules/recording/repo"
	"github.com/leksuu/platform/internal/modules/recording/usecase"
)

// ListPage bounds the page but keeps count/total_bytes global.
func TestListPageTotalsStayGlobal(t *testing.T) {
	ctx := context.Background()
	r := repo.NewMemoryRepo()
	svc := usecase.NewService(r, fakeAuth{}, &fakeStore{}, t.TempDir())
	base := time.Now().UTC()
	for i, size := range []int64{100, 200, 300} {
		rec := &domain.Recording{
			ID: string(rune('a' + i)), ClassID: "class-1", HostID: "tutor-1",
			Status: domain.StatusReady, SizeBytes: size,
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		if err := r.Create(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	page, total, totalBytes, err := svc.ListPage(ctx, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 || total != 3 || totalBytes != 600 {
		t.Fatalf("page=%d total=%d bytes=%d, want 2/3/600", len(page), total, totalBytes)
	}
	if page[0].ID != "c" {
		t.Fatalf("newest first: first page row = %s, want c", page[0].ID)
	}
	page, total, totalBytes, err = svc.ListPage(ctx, 2, 2)
	if err != nil || len(page) != 1 || total != 3 || totalBytes != 600 {
		t.Fatalf("second page=%d total=%d bytes=%d err=%v", len(page), total, totalBytes, err)
	}
}
