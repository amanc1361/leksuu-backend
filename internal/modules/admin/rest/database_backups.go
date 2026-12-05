package rest

import (
	"errors"
	"mime"
	"net/http"
	"time"

	backupdomain "github.com/leksuu/platform/internal/modules/backup/domain"
	backupusecase "github.com/leksuu/platform/internal/modules/backup/usecase"
	"github.com/leksuu/platform/internal/shared/authn"
	"github.com/leksuu/platform/internal/shared/message"
	"github.com/leksuu/platform/internal/shared/web"
)

func (h *Handler) SetDatabaseBackups(service *backupusecase.Service) { h.databaseBackups = service }
func backupError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, backupdomain.ErrUnavailable) {
		web.JSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": backupdomain.ErrUnavailable.Code, "message": message.Localize(message.Negotiate(r.Header.Get("Accept-Language")), backupdomain.ErrUnavailable.Code)}})
		return
	}
	web.Error(w, r, err)
}
func (h *Handler) ListDatabaseBackups(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.databaseBackups == nil {
		web.JSON(w, http.StatusOK, map[string]any{"available": false, "backups": []backupdomain.Backup{}})
		return
	}
	jobs, err := h.databaseBackups.List(r.Context())
	if err != nil {
		backupError(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"available": h.databaseBackups.Available(), "backups": jobs})
}
func (h *Handler) CreateDatabaseBackup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	principal, ok := authn.FromContext(r.Context())
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if h.databaseBackups == nil {
		backupError(w, r, backupdomain.ErrUnavailable)
		return
	}
	job, err := h.databaseBackups.Create(r.Context(), principal.Subject)
	if err != nil {
		backupError(w, r, err)
		return
	}
	web.JSON(w, http.StatusAccepted, job)
}
func (h *Handler) DownloadDatabaseBackup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if h.databaseBackups == nil {
		backupError(w, r, backupdomain.ErrUnavailable)
		return
	}
	job, file, err := h.databaseBackups.Open(r.Context(), r.PathValue("id"))
	if err != nil {
		backupError(w, r, err)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		backupError(w, r, backupdomain.ErrNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": job.Filename}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Only this authenticated file transfer may exceed the API's 30-second
	// default. Creation is asynchronous and never keeps an HTTP request open.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Minute))
	http.ServeContent(w, r, job.Filename, info.ModTime(), file)
}
