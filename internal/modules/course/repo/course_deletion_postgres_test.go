//go:build pgx

package repo

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/leksuu/platform/internal/modules/course/domain"
)

// This test requires a dedicated, fully migrated disposable database. It never
// uses the application's DATABASE_URL or a shared development database.
func TestPostgresCourseDeletionCascadesAndRetainsCleanup(t *testing.T) {
	dsn := os.Getenv("LEKSUU_COURSE_DELETION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated deletion test database not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	r := NewPostgresCourseRepo(pool)
	course := &domain.Course{Language: "en", CEFR: "A1", Title: "Deletion integration", ImageURL: "https://owned.test/media/course.png"}
	if err := r.CreateCourse(ctx, course); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id=$1`, course.ID)
		_, _ = pool.Exec(ctx, `DELETE FROM course_deletions WHERE course_id=$1`, course.ID)
	})
	unit := &domain.Unit{CourseID: course.ID, Title: "Unit"}
	if err := r.CreateUnit(ctx, unit); err != nil {
		t.Fatal(err)
	}
	lesson := &domain.Lesson{CourseID: course.ID, UnitID: unit.ID, Title: "Lesson", Position: 1}
	if err := r.CreateLesson(ctx, lesson); err != nil {
		t.Fatal(err)
	}
	phrase := "Delete integration " + course.ID
	payload, _ := json.Marshal(map[string]string{"phrase": phrase, "source_lang": "en"})
	item := &domain.LessonItem{LessonID: lesson.ID, Kind: domain.KindText, Payload: payload}
	if err := r.CreateItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	hash := domain.SourceHash(phrase)
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM content_translations WHERE source_hash=$1`, hash) })
	if _, err := pool.Exec(ctx, `INSERT INTO content_translations(source_hash,locale,source_text,text) VALUES ($1,'fa','Delete integration unique phrase','ترجمه')`, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO access_rules(entity_type,entity_id,requirement) VALUES ('course',$1,'free'),('unit',$2,'free'),('lesson',$3,'free')`, course.ID, unit.ID, lesson.ID); err != nil {
		t.Fatal(err)
	}
	var taskID string
	var workspace bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('localization_admin.tasks') IS NOT NULL`).Scan(&workspace); err != nil {
		t.Fatal(err)
	}
	if workspace {
		other := &domain.Course{Language: "en", CEFR: "A1", Title: "Keep translation task"}
		if err := r.CreateCourse(ctx, other); err != nil {
			t.Fatal(err)
		}
		otherUnit := &domain.Unit{CourseID: other.ID, Title: "Keep unit"}
		if err := r.CreateUnit(ctx, otherUnit); err != nil {
			t.Fatal(err)
		}
		otherLesson := &domain.Lesson{CourseID: other.ID, UnitID: otherUnit.ID, Title: "Keep lesson", Position: 1}
		if err := r.CreateLesson(ctx, otherLesson); err != nil {
			t.Fatal(err)
		}
		var runID, parentSegment, childSegment, parentTask string
		if err := pool.QueryRow(ctx, `INSERT INTO localization_admin.runs(id,provider_id,model,locale,budget_usd,provider_snapshot) VALUES(gen_random_uuid(),'fixture','fixture','fa',1,'{}') RETURNING id::text`).Scan(&runID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id=$1`, other.ID)
			_, _ = pool.Exec(ctx, `DELETE FROM localization_admin.runs WHERE id=$1`, runID)
		})
		if err := pool.QueryRow(ctx, `INSERT INTO localization_admin.segments(id,lesson_id,field_key,source_hash,source_text,locale) VALUES(gen_random_uuid(),$1,'field','hash','text','fa') RETURNING id::text`, lesson.ID).Scan(&parentSegment); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO localization_admin.segments(id,lesson_id,field_key,source_hash,source_text,locale) VALUES(gen_random_uuid(),$1,'field','hash','text','fa') RETURNING id::text`, otherLesson.ID).Scan(&childSegment); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO localization_admin.tasks(id,run_id,segment_id,expected_revision) VALUES(gen_random_uuid(),$1,$2,0) RETURNING id::text`, runID, parentSegment).Scan(&parentTask); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO localization_admin.tasks(id,run_id,segment_id,expected_revision,status,depends_on) VALUES(gen_random_uuid(),$1,$2,0,'waiting',$3) RETURNING id::text`, runID, childSegment, parentTask).Scan(&taskID); err != nil {
			t.Fatal(err)
		}
	}
	prepare := func(docs []json.RawMessage) ([]string, error) {
		if len(docs) < 4 {
			t.Fatalf("missing owned documents: %d", len(docs))
		}
		return []string{"one.mp3", "two.mp3"}, nil
	}
	if err := r.DeleteCourseFully(ctx, course.ID, "wrong", prepare); err == nil {
		t.Fatal("invalid title accepted")
	}
	if err := r.DeleteCourseFully(ctx, course.ID, course.Title, prepare); err != nil {
		t.Fatal(err)
	}
	if taskID != "" {
		var detached bool
		if err := pool.QueryRow(ctx, `SELECT depends_on IS NULL AND status='pending' FROM localization_admin.tasks WHERE id=$1`, taskID).Scan(&detached); err != nil || !detached {
			t.Fatal("dependent translation task was not preserved", err)
		}
	}
	for _, query := range []string{
		`SELECT count(*) FROM courses WHERE id=$1`,
		`SELECT count(*) FROM lessons WHERE course_id=$1`,
		`SELECT count(*) FROM units WHERE course_id=$1`,
	} {
		var n int
		if err := pool.QueryRow(ctx, query, course.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("cascade failed %s: %d %v", query, n, err)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM lesson_items WHERE id=$1`, item.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("item remains", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM access_rules WHERE entity_id IN ($1,$2,$3)`, course.ID, unit.ID, lesson.ID).Scan(&n); err != nil || n != 0 {
		t.Fatal("access rules remain", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM content_translations WHERE source_hash=$1`, hash).Scan(&n); err != nil || n != 0 {
		t.Fatal("exclusive translation remains", n, err)
	}
	outage := errors.New("storage offline")
	err = r.CleanCourseDeletion(ctx, course.ID, func(keys []string, docs []json.RawMessage) ([]string, error) { return keys[1:], outage })
	if !errors.Is(err, outage) {
		t.Fatal("outage lost", err)
	}
	jobs, err := r.CourseDeletions(ctx)
	if err != nil || len(jobs) != 1 || jobs[0].Remaining != 1 {
		t.Fatalf("manifest lost progress: %+v %v", jobs, err)
	}
	restarted := NewPostgresCourseRepo(pool)
	err = restarted.CleanCourseDeletion(ctx, course.ID, func(keys []string, docs []json.RawMessage) ([]string, error) {
		if len(keys) != 1 || keys[0] != "two.mp3" {
			t.Fatalf("wrong resume: %v", keys)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	jobs, err = restarted.CourseDeletions(ctx)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("completed cleanup remains: %v %v", jobs, err)
	}
}
