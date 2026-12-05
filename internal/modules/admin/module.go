// Package admin is the module facade for content authoring. Admin-only CRUD over
// the learning tree; writes land in the same store the course module reads.
package admin

import (
	"context"
	"net/http"

	"github.com/leksuu/platform/internal/modules/admin/rest"
	"github.com/leksuu/platform/internal/modules/admin/usecase"
	backupusecase "github.com/leksuu/platform/internal/modules/backup/usecase"
	mediadomain "github.com/leksuu/platform/internal/modules/media/domain"
)

type Deps struct {
	DatabaseBackups   *backupusecase.Service
	Repo              usecase.Repository
	Vocab             usecase.VocabStore
	Guard             rest.Guard
	LocalizationURL   string
	LocalizationToken string
	Store             mediadomain.Store
	BulkMaxBytes      int64
	CoverGenerator    *usecase.CoverGenerator
	MediaJobs         usecase.MediaJobStore
}

type Module struct {
	service           *usecase.Service
	handler           *rest.Handler
	guard             rest.Guard
	localizationURL   string
	localizationToken string
}

func New(d Deps) *Module {
	svc := usecase.NewService(d.Repo, d.Vocab, d.Store)
	svc.SetBulkMaxBytes(d.BulkMaxBytes)
	svc.SetMediaJobs(d.MediaJobs)
	if store, ok := d.Repo.(usecase.TimingExceptionStore); ok {
		svc.SetTimingExceptionStore(store)
	} else {
		svc.SetTimingExceptionStore(usecase.NewMemoryTimingExceptionStore())
	}
	handler := rest.NewHandler(svc, d.CoverGenerator)
	handler.SetDatabaseBackups(d.DatabaseBackups)
	return &Module{service: svc, handler: handler, guard: d.Guard, localizationURL: d.LocalizationURL, localizationToken: d.LocalizationToken}
}

func (m *Module) Mount(mux *http.ServeMux, prefix string) {
	m.handler.Mount(mux, prefix, m.guard)
	path := prefix + "/admin/localization/"
	mux.Handle(path, m.guard.RequireRole("admin", rest.LocalizationProxy(m.localizationURL, m.localizationToken, path)))
}

func (m *Module) StartCourseDeletionCleanup(ctx context.Context) {
	m.service.StartCourseDeletionCleanup(ctx)
}
