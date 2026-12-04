//go:build pgx

package repo

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/leksuu/platform/internal/modules/course/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
)

// Include every nested payload/prompt and archived sources. Do not infer bucket
// ownership from a filename or delete a bucket-wide prefix.
const courseStorageDocs = `
 SELECT c.id::text, to_jsonb(c) FROM courses c
 UNION ALL SELECT u.course_id::text, to_jsonb(u) FROM units u
 UNION ALL SELECT l.course_id::text, to_jsonb(l) FROM lessons l
 UNION ALL SELECT l.course_id::text, to_jsonb(i) FROM lesson_items i JOIN lessons l ON l.id=i.lesson_id
 UNION ALL SELECT l.course_id::text, to_jsonb(e) FROM exercises e JOIN lesson_items i ON i.id=e.lesson_item_id JOIN lessons l ON l.id=i.lesson_id
 UNION ALL SELECT COALESCE(s.metadata->>'course_id',''), to_jsonb(s) FROM course_import_sources s
 UNION ALL SELECT '', to_jsonb(v) FROM vocabulary_items v
 UNION ALL SELECT '', to_jsonb(r) FROM recordings r
 UNION ALL SELECT '', to_jsonb(u) FROM users u
 UNION ALL SELECT '', to_jsonb(s) FROM srs_cards s
 UNION ALL SELECT '', to_jsonb(p) FROM podcasts p
 UNION ALL SELECT '', to_jsonb(p) FROM podcast_episodes p
 UNION ALL SELECT '', to_jsonb(s) FROM stories s
 UNION ALL SELECT '', to_jsonb(s) FROM mini_stories s
 UNION ALL SELECT '', to_jsonb(p) FROM pov_variants p
 UNION ALL SELECT '', to_jsonb(p) FROM pronunciation_drills p
 UNION ALL SELECT l.course_id::text, to_jsonb(j) FROM media_processing_jobs j JOIN lesson_items i ON i.id=j.item_id JOIN lessons l ON l.id=i.lesson_id
`

func storageDocs(ctx context.Context, tx pgx.Tx, courseID string, own bool) ([]json.RawMessage, error) {
	rows, err := tx.Query(ctx, `SELECT doc FROM (`+courseStorageDocs+`) AS docs(owner,doc) WHERE (owner=$1)=$2`, courseID, own)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var docs []json.RawMessage
	for rows.Next() {
		var doc json.RawMessage
		if err := rows.Scan(&doc); err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return docs, rows.Err()
}

func (r *PostgresCourseRepo) DeleteCourseFully(ctx context.Context, id, title string, prepare func([]json.RawMessage) ([]string, error)) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	// A consistent snapshot of both ownership and cascaded children. These locks
	// also coordinate with importers and the localization source lock.
	if _, err = tx.Exec(ctx, `LOCK TABLE courses, units, lessons, lesson_items, exercises, course_import_sources, media_processing_jobs, content_translations IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	var actual string
	if err = tx.QueryRow(ctx, `SELECT title FROM courses WHERE id=$1`, id).Scan(&actual); errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrCourseNotFound
	} else if err != nil {
		return err
	}
	if actual != title {
		return apperr.ErrBadRequest
	}
	var active bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM media_processing_jobs j JOIN lesson_items i ON i.id=j.item_id JOIN lessons l ON l.id=i.lesson_id WHERE l.course_id=$1 AND j.status='running')`, id).Scan(&active); err != nil {
		return err
	}
	if active {
		return domain.ErrMediaJobConflict
	}
	hashes := map[string]bool{}
	itemRows, err := tx.Query(ctx, `SELECT i.kind,i.payload,l.course_id::text FROM lesson_items i JOIN lessons l ON l.id=i.lesson_id`)
	if err != nil {
		return err
	}
	usedElsewhere := map[string]bool{}
	for itemRows.Next() {
		var kind, owner string
		var payload json.RawMessage
		if err = itemRows.Scan(&kind, &payload, &owner); err != nil {
			itemRows.Close()
			return err
		}
		for _, text := range domain.LocalizableStrings(kind, payload) {
			hash := domain.SourceHash(text.Text)
			if owner == id {
				hashes[hash] = true
			} else {
				usedElsewhere[hash] = true
			}
		}
	}
	err = itemRows.Err()
	itemRows.Close()
	if err != nil {
		return err
	}
	for hash := range hashes {
		if !usedElsewhere[hash] {
			if _, err = tx.Exec(ctx, `DELETE FROM content_translations WHERE source_hash=$1`, hash); err != nil {
				return err
			}
		}
	}
	docs, err := storageDocs(ctx, tx, id, true)
	if err != nil {
		return err
	}
	keys, err := prepare(docs)
	if err != nil {
		return err
	}
	if keys == nil {
		keys = []string{}
	}
	// Polymorphic references have no foreign key and must be removed explicitly.
	if _, err = tx.Exec(ctx, `DELETE FROM access_rules WHERE (entity_type='course' AND entity_id=$1) OR (entity_type='unit' AND entity_id IN (SELECT id::text FROM units WHERE course_id=$1::uuid)) OR (entity_type='lesson' AND entity_id IN (SELECT id::text FROM lessons WHERE course_id=$1::uuid))`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM user_progress WHERE entity_id=$1::uuid OR entity_id IN (SELECT id FROM lessons WHERE course_id=$1 UNION ALL SELECT i.id FROM lesson_items i JOIN lessons l ON l.id=i.lesson_id WHERE l.course_id=$1 UNION ALL SELECT e.id FROM exercises e JOIN lesson_items i ON i.id=e.lesson_item_id JOIN lessons l ON l.id=i.lesson_id WHERE l.course_id=$1)`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM user_learning_records WHERE value->>'courseId'=$1 OR value->>'course_id'=$1 OR value->>'lessonId' IN (SELECT id::text FROM lessons WHERE course_id=$1::uuid) OR value->>'itemId' IN (SELECT i.id::text FROM lesson_items i JOIN lessons l ON l.id=i.lesson_id WHERE l.course_id=$1::uuid)`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `DELETE FROM admin_timing_exceptions WHERE source_id IN (SELECT i.payload->>'source_id' FROM lesson_items i JOIN lessons l ON l.id=i.lesson_id WHERE l.course_id=$1) AND source_id NOT IN (SELECT COALESCE(i.payload->>'source_id','') FROM lesson_items i JOIN lessons l ON l.id=i.lesson_id WHERE l.course_id<>$1)`, id); err != nil {
		return err
	}
	// Translation-memory tasks in other courses may depend on a task that will
	// cascade away. Detach that dependency and let their worker translate anew.
	var dependencies bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='localization_admin' AND table_name='tasks' AND column_name='depends_on')`).Scan(&dependencies); err != nil {
		return err
	}
	if dependencies {
		if _, err = tx.Exec(ctx, `UPDATE localization_admin.tasks SET depends_on=NULL,status=CASE WHEN status='waiting' THEN 'pending' ELSE status END WHERE depends_on IN (SELECT t.id FROM localization_admin.tasks t JOIN localization_admin.segments s ON s.id=t.segment_id JOIN lessons l ON l.id=s.lesson_id WHERE l.course_id=$1)`, id); err != nil {
			return err
		}
	}
	// The legacy localization workspace deliberately has no application FKs.
	var legacy bool
	if err = tx.QueryRow(ctx, `SELECT to_regclass('localization.jobs') IS NOT NULL AND to_regclass('localization.drafts') IS NOT NULL`).Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		if _, err = tx.Exec(ctx, `DELETE FROM localization.drafts WHERE job_id IN (SELECT j.id FROM localization.jobs j JOIN lessons l ON l.id=j.lesson_id WHERE l.course_id=$1)`, id); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM localization.jobs WHERE lesson_id IN (SELECT id FROM lessons WHERE course_id=$1)`, id); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(ctx, `DELETE FROM course_import_sources WHERE metadata->>'course_id'=$1`, id); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO course_deletions(course_id,title,keys) VALUES ($1,$2,$3)`, id, title, keys); err != nil {
		return err
	}
	// FK cascades remove units, lessons, items, exercises, unlocks, processing
	// jobs, pronunciation/shadowing/media progress and localization segments.
	if _, err = tx.Exec(ctx, `DELETE FROM courses WHERE id=$1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *PostgresCourseRepo) CourseDeletions(ctx context.Context) ([]domain.CourseDeletion, error) {
	rows, err := r.pool.Query(ctx, `SELECT course_id::text,title,cardinality(keys) FROM course_deletions ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	jobs := []domain.CourseDeletion{}
	for rows.Next() {
		var job domain.CourseDeletion
		if err := rows.Scan(&job.CourseID, &job.Title, &job.Remaining); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

func (r *PostgresCourseRepo) CleanCourseDeletion(ctx context.Context, id string, remove func([]string, []json.RawMessage) ([]string, error)) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	// SHARE prevents new references during deletion; normal readers keep working.
	if _, err = tx.Exec(ctx, `LOCK TABLE courses, units, lessons, lesson_items, exercises, course_import_sources, vocabulary_items, srs_cards, recordings, users, podcasts, podcast_episodes, stories, mini_stories, pov_variants, pronunciation_drills, media_processing_jobs IN SHARE MODE`); err != nil {
		return err
	}
	var keys []string
	err = tx.QueryRow(ctx, `SELECT keys FROM course_deletions WHERE course_id=$1 FOR UPDATE`, id).Scan(&keys)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	docs, err := storageDocs(ctx, tx, id, false)
	if err != nil {
		return err
	}
	remaining, cleanupErr := remove(keys, docs)
	// Persist completed keys even if the request was cancelled during a remote
	// delete. A subsequent worker resumes at the first unconfirmed object.
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if len(remaining) == 0 {
		_, err = tx.Exec(commitCtx, `DELETE FROM course_deletions WHERE course_id=$1`, id)
	} else {
		_, err = tx.Exec(commitCtx, `UPDATE course_deletions SET keys=$2 WHERE course_id=$1`, id, remaining)
	}
	if err != nil {
		return err
	}
	if err = tx.Commit(commitCtx); err != nil {
		return err
	}
	return cleanupErr
}
