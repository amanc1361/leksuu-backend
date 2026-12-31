package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/tutor/domain"
	"github.com/leksuu/platform/internal/modules/tutor/repo"
)

// Public listing pages after the approved+language filters; the admin
// listing pages over every status.
func TestListTutorsPaging(t *testing.T) {
	ctx := context.Background()
	r := repo.NewMemoryTutorRepo()
	svc := NewService(r, func() time.Time { return time.Now() })

	// A pending tutor who teaches "de" must not consume a public page slot.
	if err := r.CreateTutor(ctx, &domain.Tutor{
		ID: "tutor-pending", Name: "Pending", Languages: []string{"de"},
		Status: domain.StatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.CreateTutor(ctx, &domain.Tutor{
		ID: "tutor-de", Name: "Deutsch", Languages: []string{"de"},
		Status: domain.StatusApproved,
	}); err != nil {
		t.Fatal(err)
	}

	de, err := svc.ListTutors(ctx, "de", 1, 0)
	if err != nil || len(de) != 1 || de[0].ID != "tutor-de" {
		t.Fatalf("de page = %+v, err=%v", de, err)
	}
	all, err := svc.ListTutors(ctx, "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	page1, _ := svc.ListTutors(ctx, "", 2, 0)
	page2, _ := svc.ListTutors(ctx, "", 2, 2)
	if len(page1)+len(page2) > len(all) || len(page1) != 2 {
		t.Fatalf("pages %d+%d vs all %d", len(page1), len(page2), len(all))
	}
	admin, err := svc.AdminList(ctx, 0, 0)
	if err != nil || len(admin) != len(all)+1 {
		t.Fatalf("admin list = %d, want public %d + 1 pending", len(admin), len(all))
	}
	if beyond, _ := svc.AdminList(ctx, 10, 10000); len(beyond) != 0 {
		t.Fatalf("admin page past end = %d", len(beyond))
	}
}
