package usecase_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/leksuu/platform/internal/modules/admin/usecase"
	"github.com/leksuu/platform/internal/modules/course/domain"
	"github.com/leksuu/platform/internal/modules/course/repo"
	mediastore "github.com/leksuu/platform/internal/modules/media/store"
)

type outageStore struct {
	*mediastore.Local
	fail bool
}

func (s *outageStore) Remove(ctx context.Context, key string) error {
	if s.fail {
		return errors.New("storage offline")
	}
	return s.Local.Remove(ctx, key)
}

func TestCourseDeletionDurableRetryAndSharedAssets(t *testing.T) {
	ctx := context.Background()
	r := repo.NewMemoryCourseRepo()
	local, err := mediastore.NewLocal(t.TempDir(), "https://owned.test")
	if err != nil {
		t.Fatal(err)
	}
	store := &outageStore{Local: local}
	svc := usecase.NewService(r, nil, store)
	course := &domain.Course{Language: "en", CEFR: "A1", Title: "Delete me", ImageURL: "https://owned.test/media/cover.png"}
	other := &domain.Course{Language: "en", CEFR: "A1", Title: "Keep me", ImageURL: "https://owned.test/media/shared.mp3"}
	for _, c := range []*domain.Course{course, other} {
		if err := r.CreateCourse(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	unit := &domain.Unit{CourseID: course.ID, Title: "Chapter"}
	if err := r.CreateUnit(ctx, unit); err != nil {
		t.Fatal(err)
	}
	lesson := &domain.Lesson{CourseID: course.ID, UnitID: unit.ID, Title: "Lesson", Position: 1}
	if err := r.CreateLesson(ctx, lesson); err != nil {
		t.Fatal(err)
	}
	key := "private.mp3"
	item := &domain.LessonItem{LessonID: lesson.ID, Kind: domain.KindVideo, MediaKey: &key, Payload: json.RawMessage(`{"audio":"https://owned.test/media/shared.mp3","cover":"https://foreign.test/media/do-not-delete.png","nested":[{"audio":"https://owned.test/media/nested.mp3"}],"hls_manifest_key":"hls/item/version/master.m3u8"}`)}
	if err := r.CreateItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	orphanCover := "cover-previews/" + item.ID + "/unapproved.png"
	oldHLS := "hls/" + item.ID + "/old/seg.ts"
	keys := []string{orphanCover, oldHLS, "private.mp3", "cover.png", "shared.mp3", "nested.mp3", "do-not-delete.png", "hls/item/version/master.m3u8", "hls/item/version/v360/index.m3u8", "hls/item/version/v360/seg.ts"}
	for _, key := range keys {
		if _, err := store.Put(ctx, key, "application/octet-stream", []byte("fixture")); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.DeleteCourseFully(ctx, course.ID, "wrong name"); err == nil {
		t.Fatal("wrong confirmation accepted")
	}
	if _, err := r.Course(ctx, course.ID); err != nil {
		t.Fatal("course deleted on invalid confirmation")
	}
	if err := svc.DeleteCourseFully(ctx, course.ID, course.Title); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Course(ctx, course.ID); !errors.Is(err, domain.ErrCourseNotFound) {
		t.Fatalf("course remains: %v", err)
	}
	if items, _ := r.Items(ctx, lesson.ID); len(items) != 0 {
		t.Fatal("lesson items remain")
	}
	store.fail = true
	if err := svc.CleanCourseDeletion(ctx, course.ID); err == nil {
		t.Fatal("outage reported as success")
	}
	jobs, err := svc.CourseDeletions(ctx)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("lost cleanup manifest: %v %v", jobs, err)
	}
	// New service instance models API restart; persistence belongs to the repo.
	svc = usecase.NewService(r, nil, store)
	store.fail = false
	if err := svc.CleanCourseDeletion(ctx, course.ID); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"shared.mp3", "do-not-delete.png"} {
		if _, err := store.Stat(ctx, key); err != nil {
			t.Fatalf("deleted shared/foreign file %s", key)
		}
	}
	for _, key := range []string{orphanCover, oldHLS, "private.mp3", "cover.png", "nested.mp3", "hls/item/version/master.m3u8", "hls/item/version/v360/index.m3u8", "hls/item/version/v360/seg.ts"} {
		if _, err := os.Stat(store.Dir() + "/" + key); !os.IsNotExist(err) {
			t.Fatalf("exclusive file remains: %s (%v)", key, err)
		}
	}
	jobs, _ = svc.CourseDeletions(ctx)
	if len(jobs) != 0 {
		t.Fatal("completed manifest remains")
	}
	if err := svc.CleanCourseDeletion(ctx, course.ID); err != nil {
		t.Fatal("cleanup retry not idempotent", err)
	}
}

func TestLargeCourseCleanupMakesProgressBetweenAttempts(t *testing.T) {
	ctx := context.Background()
	r := repo.NewMemoryCourseRepo()
	store, err := mediastore.NewLocal(t.TempDir(), "https://owned.test")
	if err != nil {
		t.Fatal(err)
	}
	svc := usecase.NewService(r, nil, store)
	course := &domain.Course{Language: "en", CEFR: "A1", Title: "Large course"}
	if err := r.CreateCourse(ctx, course); err != nil {
		t.Fatal(err)
	}
	lesson := &domain.Lesson{CourseID: course.ID, Title: "Lesson", Position: 1}
	if err := r.CreateLesson(ctx, lesson); err != nil {
		t.Fatal(err)
	}
	urls := []string{}
	for i := 0; i < 105; i++ {
		key := fmt.Sprintf("large/%03d.mp3", i)
		url, err := store.Put(ctx, key, "audio/mpeg", []byte("fixture"))
		if err != nil {
			t.Fatal(err)
		}
		urls = append(urls, url)
	}
	payload, _ := json.Marshal(map[string]any{"audio": urls})
	if err := r.CreateItem(ctx, &domain.LessonItem{LessonID: lesson.ID, Kind: domain.KindAudio, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteCourseFully(ctx, course.ID, course.Title); err != nil {
		t.Fatal(err)
	}
	if err := svc.CleanCourseDeletion(ctx, course.ID); err == nil {
		t.Fatal("unfinished batch reported complete")
	}
	jobs, err := svc.CourseDeletions(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].Remaining != 5 {
		t.Fatalf("batch progress not retained: %+v %v", jobs, err)
	}
	if err := svc.CleanCourseDeletion(ctx, course.ID); err != nil {
		t.Fatal(err)
	}
	jobs, _ = svc.CourseDeletions(ctx)
	if len(jobs) != 0 {
		t.Fatal("cleanup did not finish")
	}
}
