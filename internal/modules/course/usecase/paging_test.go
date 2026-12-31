package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/course/domain"
	"github.com/leksuu/platform/internal/modules/course/repo"
	"github.com/leksuu/platform/internal/modules/course/usecase"
)

// ListCourses pages after the enabled-language filter: a disabled
// language's course never eats a slot in a learner's page.
func TestListCoursesPagingAfterEnabledFilter(t *testing.T) {
	ctx := context.Background()
	r := repo.NewMemoryCourseRepo()
	s := usecase.NewService(r, repo.NewMemoryProgressRepo(r.LessonCourseID), nil, time.Now)

	for _, c := range []domain.Course{
		{ID: "c-de", Language: "de", CEFR: "A1", Title: "Deutsch", Published: true},
		{ID: "c-fr", Language: "fr", CEFR: "A1", Title: "Français", Published: true},
		{ID: "c-en2", Language: "en", CEFR: "A2", Title: "English Next", Published: true},
	} {
		c := c
		if err := r.CreateCourse(ctx, &c); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.SaveLanguage(ctx, domain.Language{Code: "fr", Enabled: false, Position: 3}); err != nil {
		t.Fatal(err)
	}

	// Seeded en/A1 + de + en/A2 = 3 visible; fr hidden.
	all, err := s.ListCourses(ctx, "", "", 0, 0)
	if err != nil || len(all) != 3 {
		t.Fatalf("default page = %d courses, err=%v", len(all), err)
	}
	page1, _ := s.ListCourses(ctx, "", "", 2, 0)
	page2, _ := s.ListCourses(ctx, "", "", 2, 2)
	if len(page1) != 2 || len(page2) != 1 {
		t.Fatalf("pages = %d + %d, want 2 + 1", len(page1), len(page2))
	}
	seen := map[string]bool{}
	for _, c := range append(page1, page2...) {
		if seen[c.ID] {
			t.Fatalf("course %s appears on two pages", c.ID)
		}
		seen[c.ID] = true
		if c.Language == "fr" {
			t.Fatal("disabled-language course leaked into learner list")
		}
	}
	if beyond, _ := s.ListCourses(ctx, "", "", 2, 99); len(beyond) != 0 {
		t.Fatalf("page past end = %d courses", len(beyond))
	}
	// An over-large limit is capped, not an error and not unbounded.
	if capped, _ := s.ListCourses(ctx, "", "", 100000, 0); len(capped) != 3 {
		t.Fatalf("capped page = %d courses", len(capped))
	}
}

func TestAccessRulesPaging(t *testing.T) {
	ctx := context.Background()
	s := newService()
	for _, id := range []string{"l-1", "l-2", "l-3"} {
		if err := s.SetAccess(ctx, "lesson", id, domain.AccessFree); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.AccessRules(ctx, 2, 0)
	if err != nil || len(page) != 2 {
		t.Fatalf("first page = %d rules, err=%v", len(page), err)
	}
	rest, err := s.AccessRules(ctx, 2, 2)
	if err != nil || len(rest) != 1 || rest[0].EntityID == page[0].EntityID {
		t.Fatalf("second page = %+v, err=%v", rest, err)
	}
}
