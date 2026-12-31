package usecase

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/classroom/repo"
)

// Browse pages upcoming classes in start order.
func TestBrowsePaging(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(repo.NewMemoryClassRepo(), fakeTutors{"tutor-1": true}, nil, func() time.Time { return now })
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := svc.Create(ctx, "tutor-1", CreateInput{
			Title:    fmt.Sprintf("Class %d", i),
			StartUTC: now.Add(time.Duration(i+1) * time.Hour),
			Capacity: 5,
		}); err != nil {
			t.Fatal(err)
		}
	}
	page1, err := svc.Browse(ctx, "stu-1", 2, 0)
	if err != nil || len(page1) != 2 || page1[0].Title != "Class 0" {
		t.Fatalf("page1 = %+v, err=%v", page1, err)
	}
	page2, err := svc.Browse(ctx, "stu-1", 2, 2)
	if err != nil || len(page2) != 1 || page2[0].Title != "Class 2" {
		t.Fatalf("page2 = %+v, err=%v", page2, err)
	}
}
