package usecase

import (
	"context"
	"strings"
	"testing"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/shared/providererr"
)

type probeSettings struct{ cfg settingsdomain.AISettings }

func (s probeSettings) AISettings(context.Context) (settingsdomain.AISettings, error) {
	return s.cfg, nil
}

type probeFailingProvider struct{ err error }

func (probeFailingProvider) Name() string { return "openai:test-model" }
func (f probeFailingProvider) Complete(context.Context, string, string, int) (string, domain.TokenUsage, error) {
	return "", domain.TokenUsage{}, f.err
}

func TestTestProviderStub(t *testing.T) {
	svc := NewService(fakeProvider{out: "OK"})
	svc.SetSettingsProvider(probeSettings{settingsdomain.DefaultAISettings()})
	for _, feature := range []string{"chat", "writing", "pron"} {
		res, err := svc.TestProvider(context.Background(), feature)
		if err != nil {
			t.Fatal(err)
		}
		if res.OK || res.Provider != "stub" || !strings.Contains(res.Error, "stub") {
			t.Fatalf("%s: unexpected result %+v", feature, res)
		}
	}
}

func TestTestProviderSurfaces401(t *testing.T) {
	cfg := settingsdomain.DefaultAISettings()
	cfg.Chat = settingsdomain.AIProviderConfig{
		Provider: "openai_compatible", BaseURL: "https://example.invalid/v1",
		Model: "test-model", APIKey: "secret-key",
	}
	svc := NewService(fakeProvider{out: "OK"})
	svc.SetSettingsProvider(probeSettings{cfg})
	svc.SetProviderFactory(func(settingsdomain.AIProviderConfig, float64, string) Provider {
		return probeFailingProvider{err: providererr.HTTP(401, []byte(`{"error":{"message":"Incorrect API key provided"}}`), "secret-key")}
	})
	res, err := svc.TestProvider(context.Background(), "chat")
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Model != "test-model" ||
		!strings.Contains(res.Error, "401") ||
		!strings.Contains(res.Error, "Incorrect API key") ||
		strings.Contains(res.Error, "secret-key") {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestTestProviderBadFeature(t *testing.T) {
	svc := NewService(fakeProvider{out: "OK"})
	if _, err := svc.TestProvider(context.Background(), "bogus"); err == nil {
		t.Fatal("expected error for unknown feature")
	}
}
