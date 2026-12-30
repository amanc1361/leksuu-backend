// Package pronunciation scores shadowing recordings behind a swappable Scorer
// port: a deterministic stub (default) or an HTTP scoring service (Whisper +
// GOP/wav2vec2) selected by config — same API either way.
package pronunciation

import (
	"net/http"
	"time"

	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/rest"
	"github.com/leksuu/platform/internal/modules/pronunciation/usecase"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/shared/aiproxy"
)

type Deps struct {
	ProviderKind string // "stub" | "http" (env fallback; admin settings win live)
	URL          string
	APIKey       string
	Repo         domain.Repository
	Rewarder     usecase.Rewarder
	Premium      rest.Premium
	Guard        rest.Guard
	// Settings supplies live admin AI configuration (optional).
	Settings usecase.SettingsProvider
	// Quota enforces/records per-user AI caps (optional; ai service).
	Quota rest.Quota
}

type Module struct {
	svc     *usecase.Service
	handler *rest.Handler
	guard   rest.Guard
}

func New(d Deps) *Module {
	var s usecase.Scorer
	switch d.ProviderKind {
	case "http":
		s = httpScorer{url: d.URL, apiKey: d.APIKey, client: &http.Client{Timeout: 30 * time.Second}}
	default:
		s = stubScorer{}
	}
	svc := usecase.NewService(s, d.Repo, d.Rewarder)
	// The scorer is rebuilt per request from admin settings, so switching
	// stub/azure/http/gemini/openai in the panel takes effect without a redeploy.
	svc.SetScorerFactory(func(cfg settingsdomain.AISettings) usecase.Scorer {
		switch cfg.Pron.Provider {
		case "azure":
			return azureScorer{key: cfg.Pron.AzureKey, region: cfg.Pron.AzureRegion, englishAccent: cfg.EnglishAccent, client: aiproxy.Client(30*time.Second, cfg.ProxyURL)}
		case "http":
			return httpScorer{url: cfg.Pron.HTTPURL, apiKey: cfg.Pron.HTTPKey, client: aiproxy.Client(30*time.Second, cfg.ProxyURL)}
		case "gemini", "openai":
			return newLLMScorer(cfg.Pron.Provider, cfg.Pron.BaseURL, cfg.Pron.Model, cfg.Pron.APIKey, aiproxy.Client(60*time.Second, cfg.ProxyURL))
		default:
			return stubScorer{}
		}
	})
	if d.Settings != nil {
		svc.SetSettingsProvider(d.Settings)
	}
	return &Module{svc: svc, handler: rest.NewHandler(svc, d.Premium, d.Quota), guard: d.Guard}
}

func (m *Module) Service() *usecase.Service { return m.svc }

func (m *Module) Mount(mux *http.ServeMux, prefix string) { m.handler.Mount(mux, prefix, m.guard) }
