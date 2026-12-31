package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	airepo "github.com/leksuu/platform/internal/modules/ai/repo"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
)

type staticSettings struct{ ai settingsdomain.AISettings }

func (s staticSettings) AISettings(context.Context) (settingsdomain.AISettings, error) {
	return s.ai, nil
}

func TestQuotaEnforcement(t *testing.T) {
	ctx := context.Background()
	cfg := settingsdomain.DefaultAISettings()
	cfg.Caps.Free.ChatMonthly = 3
	cfg.Caps.Free.ChatDaily = 2
	cfg.Caps.Free.MonthlyUSDCents = 100
	svc := NewService(fakeProvider{out: `{"reply":"hi"}`})
	svc.SetSettingsProvider(staticSettings{cfg})
	svc.SetUsageRepository(airepo.NewMemoryUsageRepo())
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	svc.clock = func() time.Time { return now }

	for i := 0; i < 2; i++ {
		if err := svc.CheckQuota(ctx, "u1", "free", domain.FeatureChat); err != nil {
			t.Fatalf("call %d should be allowed: %v", i, err)
		}
		svc.RecordUsage(ctx, "u1", domain.FeatureChat, "stub", 1)
	}
	// Daily cap (2) reached even though monthly (3) is not.
	if err := svc.CheckQuota(ctx, "u1", "free", domain.FeatureChat); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("want quota exceeded at daily cap, got %v", err)
	}
	// Another user and the premium tier are unaffected.
	if err := svc.CheckQuota(ctx, "u2", "free", domain.FeatureChat); err != nil {
		t.Fatalf("other user blocked: %v", err)
	}
	if err := svc.CheckQuota(ctx, "u1", "premium", domain.FeatureChat); err != nil {
		t.Fatalf("premium tier blocked by free caps: %v", err)
	}
	// Next day the daily window resets; monthly still counts.
	now = now.AddDate(0, 0, 1)
	if err := svc.CheckQuota(ctx, "u1", "free", domain.FeatureChat); err != nil {
		t.Fatalf("next day should be allowed: %v", err)
	}
	svc.RecordUsage(ctx, "u1", domain.FeatureChat, "stub", 1)
	if err := svc.CheckQuota(ctx, "u1", "free", domain.FeatureChat); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("want quota exceeded at monthly cap, got %v", err)
	}
	// Next month everything resets.
	now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := svc.CheckQuota(ctx, "u1", "free", domain.FeatureChat); err != nil {
		t.Fatalf("next month should be allowed: %v", err)
	}
}

func TestQuotaUSDCeiling(t *testing.T) {
	ctx := context.Background()
	cfg := settingsdomain.DefaultAISettings()
	cfg.Caps.Free.MonthlyUSDCents = 1 // $0.01 = 10000 micro-USD
	svc := NewService(fakeProvider{out: `{"reply":"hi"}`})
	svc.SetSettingsProvider(staticSettings{cfg})
	svc.SetUsageRepository(airepo.NewMemoryUsageRepo())
	// Enough chat turns at the recalibrated unit estimate to pass the
	// 10000 micro-USD ceiling.
	for i := 0; int64(i)*domain.CostChatTurnMicroUSD < 10000; i++ {
		svc.RecordUsage(ctx, "u1", domain.FeatureChat, "stub", 1)
	}
	if err := svc.CheckQuota(ctx, "u1", "free", domain.FeatureWriting); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("want USD ceiling to block all features, got %v", err)
	}
}

func TestChatDisabledBySettings(t *testing.T) {
	cfg := settingsdomain.DefaultAISettings()
	cfg.Enabled = false
	svc := NewService(fakeProvider{out: `{"reply":"hi"}`})
	svc.SetSettingsProvider(staticSettings{cfg})
	_, _, _, err := svc.Chat(context.Background(), domain.ChatInput{
		Messages: []domain.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("want ai.disabled, got %v", err)
	}
}

type failingProvider struct{ name string }

func (p failingProvider) Name() string { return p.name }
func (p failingProvider) Complete(context.Context, string, string, int) (string, domain.TokenUsage, error) {
	return "", domain.TokenUsage{}, errors.New("provider down")
}

func TestChatFallsBackToFallbackProvider(t *testing.T) {
	cfg := settingsdomain.DefaultAISettings()
	cfg.Chat = settingsdomain.AIProviderConfig{Provider: "openai_compatible", BaseURL: "https://a.test", Model: "primary"}
	cfg.Fallback = settingsdomain.AIProviderConfig{Provider: "openai_compatible", BaseURL: "https://b.test", Model: "backup"}
	svc := NewService(fakeProvider{out: `{"reply":"hi"}`})
	svc.SetSettingsProvider(staticSettings{cfg})
	svc.SetProviderFactory(func(c settingsdomain.AIProviderConfig, _ float64, _ string) Provider {
		if c.Model == "primary" {
			return failingProvider{name: "openai:primary"}
		}
		return fakeProvider{out: `{"reply":"from backup"}`}
	})
	rep, provider, _, err := svc.Chat(context.Background(), domain.ChatInput{
		Messages: []domain.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Reply != "from backup" || provider != "fake" {
		t.Fatalf("fallback not used: reply=%q provider=%q", rep.Reply, provider)
	}
}

// systemRecordingProvider captures the system prompt.
type systemRecordingProvider struct{ system *string }

func (systemRecordingProvider) Name() string { return "rec" }
func (p systemRecordingProvider) Complete(_ context.Context, system, _ string, _ int) (string, domain.TokenUsage, error) {
	*p.system = system
	return `{"reply":"Hallo!"}`, domain.TokenUsage{}, nil
}

func TestChatPromptTargetLanguageOnly(t *testing.T) {
	var system string
	svc := NewService(systemRecordingProvider{system: &system})
	if _, _, _, err := svc.Chat(context.Background(), domain.ChatInput{
		Messages:   []domain.ChatMessage{{Role: "user", Content: "Hallo"}},
		TargetLang: "de", NativeLang: "fa",
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(system, `"translation"`) {
		t.Fatalf("chat prompt must not request a translation:\n%s", system)
	}
	for _, want := range []string{"ONLY in the TARGET language", "Never use the learner's native language", "brief correction"} {
		if !strings.Contains(system, want) {
			t.Fatalf("chat prompt missing %q:\n%s", want, system)
		}
	}
}

func TestVoiceConfigRemainingMinutes(t *testing.T) {
	ctx := context.Background()
	cfg := settingsdomain.DefaultAISettings()
	cfg.Voice.Enabled = true
	cfg.Voice.APIKey = "voice-key"
	svc := NewService(fakeProvider{out: `{}`})
	svc.SetSettingsProvider(staticSettings{cfg})
	svc.SetUsageRepository(airepo.NewMemoryUsageRepo())
	svc.RecordUsage(ctx, "u1", domain.FeatureVoice, "gemini", 12)
	vc := svc.VoiceConfig(ctx, "u1", "premium") // premium cap 30 min
	if !vc.Enabled || vc.Provider != "gemini" || vc.RemainingMinMonth != 18 {
		t.Fatalf("unexpected voice config: %+v", vc)
	}
}
