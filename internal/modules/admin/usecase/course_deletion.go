package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"sort"
	"strings"
	"time"

	coursedomain "github.com/leksuu/platform/internal/modules/course/domain"
	mediadomain "github.com/leksuu/platform/internal/modules/media/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
)

var errCourseCleanupPending = errors.New("course file cleanup pending")

// Optional port keeps authoring repository implementations backwards compatible.
type CourseDeletionRepository interface {
	DeleteCourseFully(context.Context, string, string, func([]json.RawMessage) ([]string, error)) error
	CourseDeletions(context.Context) ([]coursedomain.CourseDeletion, error)
	// The repository locks content writes while checking references and removing
	// objects, so a concurrent import cannot attach a key between check and delete.
	CleanCourseDeletion(context.Context, string, func([]string, []json.RawMessage) ([]string, error)) error
}

func deletionKeys(store mediadomain.DeletionStore, docs []json.RawMessage) map[string]bool {
	keys := map[string]bool{}
	for _, doc := range docs {
		for _, key := range coursedomain.StorageReferences(doc, store.KeyFromReference) {
			keys[key] = true
		}
	}
	return keys
}

func (s *Service) DeleteCourseFully(ctx context.Context, id, title string) error {
	repo, ok := s.repo.(CourseDeletionRepository)
	if !ok {
		return apperr.ErrInternal
	}
	store, ok := s.store.(mediadomain.DeletionStore)
	if !ok {
		return apperr.ErrInternal
	}
	if strings.TrimSpace(id) == "" || title == "" {
		return apperr.ErrBadRequest
	}
	return repo.DeleteCourseFully(ctx, id, title, func(docs []json.RawMessage) ([]string, error) {
		keys := deletionKeys(store, docs)
		prefixes := map[string]bool{}
		for _, doc := range docs {
			var item struct {
				ID       string `json:"id"`
				LessonID string `json:"lesson_id"`
				Kind     string `json:"kind"`
			}
			if json.Unmarshal(doc, &item) != nil || item.ID == "" || item.LessonID == "" {
				continue
			}
			// These directories are owned by one item, including superseded
			// HLS versions and generated covers never approved into a payload.
			if item.Kind == "video" || item.Kind == "music" {
				prefixes["hls/"+item.ID+"/"] = true
			}
			if item.Kind == "video" || item.Kind == "music" || item.Kind == "podcast" || item.Kind == "story" {
				prefixes["cover-previews/"+item.ID+"/"] = true
			}
		}
		for key := range keys {
			// HLS uses a version directory containing master, variants and segments.
			if strings.HasPrefix(key, "hls/") && path.Base(key) == "master.m3u8" && len(strings.Split(key, "/")) >= 4 {
				prefixes[path.Dir(key)+"/"] = true
			}
		}
		for prefix := range prefixes {
			objects, err := store.List(ctx, prefix)
			if err != nil {
				return nil, err
			}
			for _, object := range objects {
				if strings.HasPrefix(object, prefix) {
					keys[object] = true
				}
			}
		}
		out := make([]string, 0, len(keys))
		for key := range keys {
			out = append(out, key)
		}
		sort.Strings(out)
		return out, nil
	})
}

func (s *Service) CourseDeletions(ctx context.Context) ([]coursedomain.CourseDeletion, error) {
	repo, ok := s.repo.(CourseDeletionRepository)
	if !ok {
		return []coursedomain.CourseDeletion{}, nil
	}
	return repo.CourseDeletions(ctx)
}

func (s *Service) CleanCourseDeletion(ctx context.Context, id string) error {
	repo, ok := s.repo.(CourseDeletionRepository)
	if !ok {
		return apperr.ErrInternal
	}
	store, ok := s.store.(mediadomain.DeletionStore)
	if !ok {
		return apperr.ErrInternal
	}
	return repo.CleanCourseDeletion(ctx, id, func(keys []string, docs []json.RawMessage) ([]string, error) {
		started := time.Now()
		used := deletionKeys(store, docs)
		for index, key := range keys {
			if err := ctx.Err(); err != nil {
				return keys[index:], err
			}
			if index >= 100 || time.Since(started) > 10*time.Second {
				return keys[index:], errCourseCleanupPending
			}
			if used[key] {
				continue
			}
			sharedHLS := false
			for ref := range used {
				if strings.HasPrefix(ref, "hls/") && path.Base(ref) == "master.m3u8" && strings.HasPrefix(key, path.Dir(ref)+"/") {
					sharedHLS = true
					break
				}
			}
			if sharedHLS {
				continue
			}
			if err := store.Remove(ctx, key); err != nil && !errors.Is(err, mediadomain.ErrNotFound) {
				return keys[index:], err
			}
		}
		return nil, nil
	})
}

// Retry persisted manifests after outages and API restarts. Each attempt is
// bounded and failed work stays in the database, never reported as complete.
func (s *Service) StartCourseDeletionCleanup(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			attempt, cancel := context.WithTimeout(ctx, 45*time.Second)
			jobs, err := s.CourseDeletions(attempt)
			if err == nil {
				for _, job := range jobs {
					if attempt.Err() != nil {
						break
					}
					for attempt.Err() == nil {
						err := s.CleanCourseDeletion(attempt, job.CourseID)
						if !errors.Is(err, errCourseCleanupPending) {
							break
						}
					}
				}
			}
			cancel()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
