package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/course/domain"
	"github.com/leksuu/platform/internal/modules/course/repo"
	"github.com/leksuu/platform/internal/modules/course/usecase"
)

// The batch reads must return exactly what the per-lesson/per-item reads did.
func TestBatchReadsMatchSingles(t *testing.T) {
	ctx := context.Background()
	r := repo.NewMemoryCourseRepo()

	lessons := []string{"lesson-greetings", "lesson-introductions"}
	batch, err := r.ItemsForLessons(ctx, lessons)
	if err != nil {
		t.Fatal(err)
	}
	var singles []domain.LessonItem
	for _, id := range lessons {
		items, err := r.Items(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		singles = append(singles, items...)
	}
	if len(batch) != len(singles) {
		t.Fatalf("ItemsForLessons = %d items, singles = %d", len(batch), len(singles))
	}
	for i := range batch {
		if batch[i].ID != singles[i].ID || batch[i].LessonID != singles[i].LessonID {
			t.Fatalf("item %d: batch %s/%s, single %s/%s", i, batch[i].ID, batch[i].LessonID, singles[i].ID, singles[i].LessonID)
		}
	}

	var itemIDs []string
	for _, it := range batch {
		itemIDs = append(itemIDs, it.ID)
	}
	exBatch, err := r.ExercisesForItems(ctx, itemIDs)
	if err != nil {
		t.Fatal(err)
	}
	var exSingles []domain.Exercise
	for _, id := range itemIDs {
		exs, err := r.Exercises(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		exSingles = append(exSingles, exs...)
	}
	if len(exBatch) != len(exSingles) {
		t.Fatalf("ExercisesForItems = %d, singles = %d", len(exBatch), len(exSingles))
	}
	for i := range exBatch {
		if exBatch[i].ID != exSingles[i].ID {
			t.Fatalf("exercise %d: batch %s, single %s", i, exBatch[i].ID, exSingles[i].ID)
		}
	}

	if got, err := r.ItemsForLessons(ctx, nil); err != nil || got != nil {
		t.Fatalf("empty ItemsForLessons = %v, %v", got, err)
	}
	if got, err := r.ExercisesForItems(ctx, nil); err != nil || got != nil {
		t.Fatalf("empty ExercisesForItems = %v, %v", got, err)
	}
}

// Sampling: at most n, no duplicates, only from the requested lessons.
func TestSampleExercisesForLessons(t *testing.T) {
	ctx := context.Background()
	r := repo.NewMemoryCourseRepo()

	all, err := r.SampleExercisesForLessons(ctx, []string{"lesson-greetings"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	// Greetings holds 5 seeded exercises (item-g3 x2, item-g-grammar-ex x3).
	if len(all) != 5 {
		t.Fatalf("sample of whole lesson = %d exercises, want 5", len(all))
	}
	seen := map[string]bool{}
	for _, e := range all {
		if seen[e.ID] {
			t.Fatalf("duplicate exercise %s in sample", e.ID)
		}
		seen[e.ID] = true
		if e.LessonItemID != "item-g3" && e.LessonItemID != "item-g-grammar-ex" {
			t.Fatalf("exercise %s from outside the sampled lesson", e.ID)
		}
	}
	two, err := r.SampleExercisesForLessons(ctx, []string{"lesson-greetings"}, 2)
	if err != nil || len(two) != 2 {
		t.Fatalf("sample n=2: %d exercises, err=%v", len(two), err)
	}
	if got, err := r.SampleExercisesForLessons(ctx, nil, 5); err != nil || got != nil {
		t.Fatalf("empty sample = %v, %v", got, err)
	}
}

// PracticeExercises draws only from accessible lessons: the free first
// lesson for a new learner, plus completed lessons once recorded.
func TestPracticeExercisesAccessibleOnly(t *testing.T) {
	ctx := context.Background()
	courses := repo.NewMemoryCourseRepo()
	progress := repo.NewMemoryProgressRepo(courses.LessonCourseID)
	s := usecase.NewService(courses, progress, nil, time.Now)

	exs, err := s.PracticeExercises(ctx, "learner-1", "course-en-a1", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(exs) != 5 {
		t.Fatalf("new learner practice = %d exercises, want the 5 of lesson 1", len(exs))
	}
	for _, e := range exs {
		if e.LessonItemID == "item-intro-ex" {
			t.Fatal("practice leaked exercises from a locked lesson")
		}
	}

	// Completing lesson 2 widens the pool by its 3 exercises.
	if err := progress.Record(ctx, domain.ProgressEntry{
		UserID: "learner-1", EntityType: domain.EntityLesson,
		EntityID: "lesson-introductions", Status: domain.StatusCompleted,
		OccurredAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	exs, err = s.PracticeExercises(ctx, "learner-1", "course-en-a1", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(exs) != 8 {
		t.Fatalf("after completion practice = %d exercises, want 8", len(exs))
	}

	// n is still honoured (and an out-of-range n still defaults to 5).
	if exs, _ = s.PracticeExercises(ctx, "learner-1", "course-en-a1", 3); len(exs) != 3 {
		t.Fatalf("n=3 practice = %d exercises", len(exs))
	}
	if exs, _ = s.PracticeExercises(ctx, "learner-1", "course-en-a1", 99); len(exs) != 5 {
		t.Fatalf("n=99 practice = %d exercises, want default 5", len(exs))
	}
}
