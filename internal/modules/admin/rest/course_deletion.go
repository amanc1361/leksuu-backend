package rest

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"time"

	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/web"
)

func (h *Handler) DeleteCourseFully(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title string `json:"title"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	// Leave time to send a response before the HTTP server's 30-second write
	// deadline, including when a database lock or storage listing times out.
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	id := r.PathValue("id")
	if err := h.svc.DeleteCourseFully(ctx, id, in.Title); err != nil {
		log.Printf("course deletion failed: course_id=%s error=%v", id, err)
		web.Error(w, r, err)
		return
	}
	// The committed manifest is durable and the existing cleanup worker resumes
	// it after restarts. Object-store latency must not hold the HTTP response.
	web.JSON(w, http.StatusAccepted, map[string]any{"course_id": id, "storage_pending": true})
}

func (h *Handler) cleanupResponse(w http.ResponseWriter, r *http.Request, id string) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := h.svc.CleanCourseDeletion(ctx, id); err != nil {
		web.JSON(w, http.StatusAccepted, map[string]any{"course_id": id, "storage_pending": true})
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"course_id": id, "storage_pending": false})
}

func (h *Handler) RetryCourseDeletion(w http.ResponseWriter, r *http.Request) {
	h.cleanupResponse(w, r, r.PathValue("id"))
}
func (h *Handler) CourseDeletions(w http.ResponseWriter, r *http.Request) {
	jobs, err := h.svc.CourseDeletions(r.Context())
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"deletions": jobs})
}
