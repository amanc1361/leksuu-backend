package usecase

import (
	"context"
	"testing"

	"github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/modules/settings/repo"
)

func TestAISettingsDefaults(t *testing.T) {
	svc := NewService(repo.NewMemorySettingsRepo())
	ai, err := svc.AISettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !ai.Enabled || ai.ExplanationLang != "target" || ai.EnglishAccent != "en-US" {
		t.Fatalf("unexpected defaults: %+v", ai)
	}
	if ai.Chat.Provider != "stub" || ai.Pron.Provider != "stub" || ai.Voice.Enabled {
		t.Fatalf("providers should default to stub/voice off: %+v", ai)
	}
	if ai.Caps.Free.ChatMonthly != 60 || ai.Caps.Premium.VoiceMonthlyMin != 30 || ai.Caps.Pro.MonthlyUSDCents != 400 {
		t.Fatalf("unexpected caps: %+v", ai.Caps)
	}
	if ai.Temperature != 0.4 || ai.MaxHistoryTurns != 12 {
		t.Fatalf("unexpected temperature/history: %v %d", ai.Temperature, ai.MaxHistoryTurns)
	}
}

func TestAISettingsNormalize(t *testing.T) {
	ai := domain.DefaultAISettings()
	ai.ExplanationLang = "bogus"
	ai.EnglishAccent = "en-AU"
	ai.Chat.Provider = "whatever"
	ai.Pron.Provider = "nope"
	ai.Voice.Provider = "claude"
	ai.Voice.SessionMaxMin = 0
	ai.Caps.Free.ChatMonthly = -5
	ai.Temperature = 9
	ai.MaxHistoryTurns = 0
	ai.Normalize()
	if ai.ExplanationLang != "target" || ai.EnglishAccent != "en-US" ||
		ai.Chat.Provider != "stub" || ai.Pron.Provider != "stub" ||
		ai.Voice.Provider != "gemini" || ai.Voice.SessionMaxMin != 15 ||
		ai.Caps.Free.ChatMonthly != 60 || ai.Temperature != 0.4 || ai.MaxHistoryTurns != 12 {
		t.Fatalf("normalize failed: %+v", ai)
	}
	// A deliberate zero cap stays zero (feature disabled for the tier).
	ai.Caps.Free.VoiceMonthlyMin = 0
	ai.Normalize()
	if ai.Caps.Free.VoiceMonthlyMin != 0 {
		t.Fatalf("zero cap must be kept, got %d", ai.Caps.Free.VoiceMonthlyMin)
	}
}

func TestAISettingsSecretMaskingAndMerge(t *testing.T) {
	svc := NewService(repo.NewMemorySettingsRepo())
	ctx := context.Background()

	in := domain.Defaults()
	in.AI.Chat = domain.AIProviderConfig{Provider: "openai_compatible", BaseURL: "https://example.test/v1", Model: "m1", APIKey: "secret-chat"}
	in.AI.Pron = domain.AIPronConfig{Provider: "azure", AzureKey: "secret-azure", AzureRegion: "westeurope"}
	if _, err := svc.Update(ctx, in); err != nil {
		t.Fatal(err)
	}

	// Admin-facing view is masked; internal view keeps the real keys.
	stored, _ := svc.Get(ctx)
	masked := stored.Masked()
	if masked.AI.Chat.APIKey != domain.SecretMask || masked.AI.Pron.AzureKey != domain.SecretMask {
		t.Fatalf("secrets not masked: %+v", masked.AI)
	}
	if masked.AI.Writing.APIKey != "" {
		t.Fatalf("unset secret must stay empty, got %q", masked.AI.Writing.APIKey)
	}
	ai, _ := svc.AISettings(ctx)
	if ai.Chat.APIKey != "secret-chat" || ai.Pron.AzureKey != "secret-azure" {
		t.Fatalf("internal settings lost secrets: %+v", ai)
	}

	// Saving the masked form back must not wipe the stored keys.
	form := masked
	form.AI.Chat.Model = "m2"
	if _, err := svc.Update(ctx, form); err != nil {
		t.Fatal(err)
	}
	ai, _ = svc.AISettings(ctx)
	if ai.Chat.APIKey != "secret-chat" || ai.Chat.Model != "m2" || ai.Pron.AzureKey != "secret-azure" {
		t.Fatalf("masked save wiped secrets: %+v", ai)
	}

	// Empty secret fields also keep the stored value; a new key replaces it.
	form = domain.Defaults()
	form.AI.Chat.APIKey = ""
	form.AI.Pron.AzureKey = "new-azure-key"
	if _, err := svc.Update(ctx, form); err != nil {
		t.Fatal(err)
	}
	ai, _ = svc.AISettings(ctx)
	if ai.Chat.APIKey != "secret-chat" || ai.Pron.AzureKey != "new-azure-key" {
		t.Fatalf("secret merge wrong: %+v", ai)
	}

	// A payload with no AI block at all keeps the stored AI configuration.
	bare := domain.Defaults()
	bare.AI = domain.AISettings{}
	if _, err := svc.Update(ctx, bare); err != nil {
		t.Fatal(err)
	}
	ai, _ = svc.AISettings(ctx)
	if ai.Chat.APIKey != "secret-chat" || !ai.Enabled {
		t.Fatalf("zero AI payload must keep stored AI config: %+v", ai)
	}
}

func TestAISettingsPronLLMProviders(t *testing.T) {
	for _, provider := range []string{"gemini", "openai"} {
		ai := domain.DefaultAISettings()
		ai.Pron = domain.AIPronConfig{Provider: provider, BaseURL: " https://example.test/v1 ", Model: " m ", APIKey: "secret-pron"}
		ai.Normalize()
		if ai.Pron.Provider != provider || ai.Pron.BaseURL != "https://example.test/v1" || ai.Pron.Model != "m" {
			t.Fatalf("pron %s normalize failed: %+v", provider, ai.Pron)
		}
	}
	ai := domain.DefaultAISettings()
	ai.Pron.Provider = "claude"
	ai.Normalize()
	if ai.Pron.Provider != "stub" {
		t.Fatalf("unknown pron provider must fall back to stub, got %q", ai.Pron.Provider)
	}

	// The pron LLM key is masked for admins and preserved on save.
	svc := NewService(repo.NewMemorySettingsRepo())
	ctx := context.Background()
	in := domain.Defaults()
	in.AI.Pron = domain.AIPronConfig{Provider: "gemini", APIKey: "secret-pron"}
	if _, err := svc.Update(ctx, in); err != nil {
		t.Fatal(err)
	}
	stored, _ := svc.Get(ctx)
	if masked := stored.Masked(); masked.AI.Pron.APIKey != domain.SecretMask {
		t.Fatalf("pron api key not masked: %q", masked.AI.Pron.APIKey)
	}
	// Saving the masked form back must not wipe the stored key.
	again := stored.Masked()
	if _, err := svc.Update(ctx, again); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.AISettings(ctx)
	if got.Pron.APIKey != "secret-pron" || got.Pron.Provider != "gemini" {
		t.Fatalf("pron secret lost on masked save: %+v", got.Pron)
	}
}

func TestAISettingsProxyURLSecretAndValidation(t *testing.T) {
	svc := NewService(repo.NewMemorySettingsRepo())
	ctx := context.Background()

	in := domain.Defaults()
	in.AI.ProxyURL = "socks5://alice:s3cret@proxy.example.com:1080"
	if _, err := svc.Update(ctx, in); err != nil {
		t.Fatal(err)
	}
	stored, _ := svc.Get(ctx)
	if stored.Masked().AI.ProxyURL != domain.SecretMask {
		t.Fatalf("proxy_url not masked: %q", stored.Masked().AI.ProxyURL)
	}
	ai, _ := svc.AISettings(ctx)
	if ai.ProxyURL != "socks5://alice:s3cret@proxy.example.com:1080" {
		t.Fatalf("internal proxy_url lost: %q", ai.ProxyURL)
	}

	// Masked/empty saves keep the stored proxy; a new value replaces it.
	form := stored.Masked()
	if _, err := svc.Update(ctx, form); err != nil {
		t.Fatal(err)
	}
	form.AI.ProxyURL = ""
	if _, err := svc.Update(ctx, form); err != nil {
		t.Fatal(err)
	}
	ai, _ = svc.AISettings(ctx)
	if ai.ProxyURL != "socks5://alice:s3cret@proxy.example.com:1080" {
		t.Fatalf("masked/empty save wiped proxy_url: %q", ai.ProxyURL)
	}
	form.AI.ProxyURL = "http://proxy2.example.com:8080"
	if _, err := svc.Update(ctx, form); err != nil {
		t.Fatal(err)
	}
	ai, _ = svc.AISettings(ctx)
	if ai.ProxyURL != "http://proxy2.example.com:8080" {
		t.Fatalf("proxy_url replace failed: %q", ai.ProxyURL)
	}

	// Invalid proxy URLs are rejected at save and nothing is persisted.
	form.AI.ProxyURL = "ftp://proxy.example.com:21"
	if _, err := svc.Update(ctx, form); err != domain.ErrInvalidProxy {
		t.Fatalf("invalid proxy err = %v, want ErrInvalidProxy", err)
	}
	ai, _ = svc.AISettings(ctx)
	if ai.ProxyURL != "http://proxy2.example.com:8080" {
		t.Fatalf("rejected save persisted proxy_url: %q", ai.ProxyURL)
	}
}
