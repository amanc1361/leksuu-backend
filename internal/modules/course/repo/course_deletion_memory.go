package repo

import (
	"context"
	"encoding/json"

	"github.com/leksuu/platform/internal/modules/course/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
)

func (r *MemoryCourseRepo) deletionDocs(courseID string, own bool) []json.RawMessage {
	var docs []json.RawMessage
	add := func(v any, owner string) {
		if (owner == courseID) == own {
			if item, ok := v.(domain.LessonItem); ok {
				v = map[string]any{"id": item.ID, "lesson_id": item.LessonID, "kind": item.Kind, "payload": item.Payload, "media_key": item.MediaKey}
			}
			b, _ := json.Marshal(v)
			docs = append(docs, b)
		}
	}
	for _, c := range r.courses {
		add(c, c.ID)
	}
	for owner, units := range r.units {
		for _, unit := range units {
			add(unit, owner)
		}
	}
	for owner, lessons := range r.lessons {
		for _, lesson := range lessons {
			add(lesson, owner)
			for _, item := range r.items[lesson.ID] {
				add(item, owner)
				for _, ex := range r.exs[item.ID] {
					add(ex, owner)
				}
			}
		}
	}
	for _, src := range r.imports {
		var meta map[string]any
		_ = json.Unmarshal(src.Metadata, &meta)
		owner, _ := meta["course_id"].(string)
		add(src, owner)
	}
	return docs
}

func (r *MemoryCourseRepo) DeleteCourseFully(_ context.Context, id, title string, prepare func([]json.RawMessage) ([]string, error)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	index := -1
	for i, c := range r.courses {
		if c.ID == id {
			index = i
			if c.Title != title {
				return apperr.ErrBadRequest
			}
			break
		}
	}
	if index < 0 {
		return domain.ErrCourseNotFound
	}
	hashes := map[string]bool{}
	usedElsewhere := map[string]bool{}
	for owner, lessons := range r.lessons {
		for _, lesson := range lessons {
			for _, item := range r.items[lesson.ID] {
				for _, text := range domain.LocalizableStrings(item.Kind, item.Payload) {
					hash := domain.SourceHash(text.Text)
					if owner == id {
						hashes[hash] = true
					} else {
						usedElsewhere[hash] = true
					}
				}
			}
		}
	}
	keys, err := prepare(r.deletionDocs(id, true))
	if err != nil {
		return err
	}
	for key, translation := range r.translations {
		if hashes[translation.SourceHash] && !usedElsewhere[translation.SourceHash] {
			delete(r.translations, key)
		}
	}
	if r.deletions == nil {
		r.deletions = map[string]domain.CourseDeletion{}
	}
	r.deletions[id] = domain.CourseDeletion{CourseID: id, Title: title, Keys: keys, Remaining: len(keys)}
	ids := map[string]bool{id: true}
	for _, unit := range r.units[id] {
		ids[unit.ID] = true
	}
	for _, lesson := range r.lessons[id] {
		ids[lesson.ID] = true
		for _, item := range r.items[lesson.ID] {
			delete(r.exs, item.ID)
		}
		delete(r.items, lesson.ID)
		delete(r.lessonCourse, lesson.ID)
	}
	delete(r.units, id)
	delete(r.lessons, id)
	for key, rule := range r.accessRules {
		if ids[rule.EntityID] {
			delete(r.accessRules, key)
		}
	}
	imports := r.imports[:0]
	for _, src := range r.imports {
		var meta map[string]any
		_ = json.Unmarshal(src.Metadata, &meta)
		if meta["course_id"] != id {
			imports = append(imports, src)
		}
	}
	r.imports = imports
	r.courses = append(r.courses[:index], r.courses[index+1:]...)
	return nil
}

func (r *MemoryCourseRepo) CourseDeletions(_ context.Context) ([]domain.CourseDeletion, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	jobs := []domain.CourseDeletion{}
	for _, job := range r.deletions {
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func (r *MemoryCourseRepo) CleanCourseDeletion(_ context.Context, id string, remove func([]string, []json.RawMessage) ([]string, error)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	job, ok := r.deletions[id]
	if !ok {
		return nil
	}
	remaining, err := remove(job.Keys, r.deletionDocs(id, false))
	if len(remaining) == 0 {
		delete(r.deletions, id)
	} else {
		job.Keys = remaining
		job.Remaining = len(remaining)
		r.deletions[id] = job
	}
	return err
}
