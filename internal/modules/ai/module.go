// Package ai is the module facade for AI-assisted authoring. The provider is
// chosen by config: a deterministic stub (default) or any OpenAI-compatible
// endpoint (self-hosted open model, etc.). NOTE: generated content is a *draft*
// — it is published only after an admin reviews it.
package ai

import (
	"net/http"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/ai/rest"
	"github.com/leksuu/platform/internal/modules/ai/usecase"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/shared/aiproxy"
)

type Deps struct {
	ProviderKind    string // "stub" | "openai" (env fallback; admin settings win live)
	BaseURL         string
	Model           string
	APIKey          string
	DisableThinking bool
	Guard           rest.Guard
	// Settings supplies live admin AI configuration (optional).
	Settings usecase.SettingsProvider
	// Usage is the usage ledger behind per-user caps (optional).
	Usage domain.UsageRepository
	// Tokens verifies single-use ws-tickets for the live voice relay.
	Tokens rest.TokenParser
}

type Module struct {
	svc     *usecase.Service
	handler *rest.Handler
	guard   rest.Guard
}

func New(d Deps) *Module {
	var p usecase.Provider
	switch d.ProviderKind {
	case "openai":
		p = openAIProvider{baseURL: d.BaseURL, model: d.Model, apiKey: d.APIKey, temperature: 0.4, noThink: d.DisableThinking, client: aiproxy.Client(120*time.Second, "")}
	default:
		p = stubProvider{}
	}
	svc := usecase.NewService(p)
	// Providers are rebuilt per request from admin settings, so switching
	// model/provider in the panel takes effect without a redeploy.
	svc.SetProviderFactory(func(cfg settingsdomain.AIProviderConfig, temperature float64, proxyURL string) usecase.Provider {
		if cfg.Provider == "openai_compatible" {
			return openAIProvider{baseURL: cfg.BaseURL, model: cfg.Model, apiKey: cfg.APIKey, temperature: temperature, noThink: d.DisableThinking, client: aiproxy.Client(120*time.Second, proxyURL)}
		}
		return stubProvider{}
	})
	if d.Settings != nil {
		svc.SetSettingsProvider(d.Settings)
	}
	if d.Usage != nil {
		svc.SetUsageRepository(d.Usage)
	}
	handler := rest.NewHandler(svc)
	if d.Tokens != nil {
		handler.SetTokenParser(d.Tokens)
	}
	return &Module{svc: svc, handler: handler, guard: d.Guard}
}

// Service exposes the AI usecase (quota checks for pronunciation, reports).
func (m *Module) Service() *usecase.Service { return m.svc }

func (m *Module) Mount(mux *http.ServeMux, prefix string) { m.handler.Mount(mux, prefix, m.guard) }

// SetPronTester wires the pronunciation probe for POST /admin/ai/test.
func (m *Module) SetPronTester(t usecase.PronTester) { m.svc.SetPronTester(t) }

// SetPremium puts the coach behind the learning subscription.
func (m *Module) SetPremium(p rest.Premium) { m.handler.SetPremium(p) }
