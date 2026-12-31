package domain

import (
	"net/url"
	"strings"
)

// SecretMask replaces stored API keys in admin-facing settings responses.
const SecretMask = "••••••••"

// AIProviderConfig selects one chat-completion backend. Provider is
// "stub" (deterministic, no network) or "openai_compatible" (any endpoint
// exposing POST /chat/completions: Gemini, OpenAI, Azure OpenAI, Qwen, ...).
type AIProviderConfig struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
	Model    string `json:"model"`
	APIKey   string `json:"api_key"`
}

// AIPronConfig selects the pronunciation scorer:
// "stub" | "azure" | "http" | "gemini" | "openai". The gemini/openai scorers
// are LLM audio models reached through an OpenAI-compatible chat endpoint;
// BaseURL/Model may stay empty to use the provider defaults.
type AIPronConfig struct {
	Provider    string `json:"provider"`
	AzureKey    string `json:"azure_key"`
	AzureRegion string `json:"azure_region"`
	HTTPURL     string `json:"http_url"`
	HTTPKey     string `json:"http_key"`
	BaseURL     string `json:"base_url"`
	Model       string `json:"model"`
	APIKey      string `json:"api_key"`
}

// AIVoiceConfig configures live voice conversation (the relay reads this
// live; the frontend sees the safe subset via GET /ai/voice/config).
// APIKey is optional: when empty the chat key is reused if the chat
// provider is the same family (see AISettings.VoiceAPIKey); otherwise a
// voice key is required. Model may stay empty for the provider default
// (see AISettings.VoiceModel).
type AIVoiceConfig struct {
	Enabled        bool   `json:"enabled"`
	Provider       string `json:"provider"` // "gemini" | "openai"
	Model          string `json:"model"`
	APIKey         string `json:"api_key"`
	SessionMaxMin  int    `json:"session_max_min"`
	IdleTimeoutSec int    `json:"idle_timeout_sec"`
}

// Default live-voice models per provider (admin-editable via Voice.Model).
const (
	DefaultVoiceModelOpenAI = "gpt-realtime"
	DefaultVoiceModelGemini = "gemini-3.8-flash-live-preview"
)

// VoiceModel resolves the live-voice model: the admin value, or the
// provider default when empty.
func (a AISettings) VoiceModel() string {
	if m := strings.TrimSpace(a.Voice.Model); m != "" {
		return m
	}
	if a.Voice.Provider == "openai" {
		return DefaultVoiceModelOpenAI
	}
	return DefaultVoiceModelGemini
}

// VoiceAPIKey resolves the key for the live-voice provider: the dedicated
// voice key when set, else the chat key when the chat provider is the same
// family — OpenAI voice with an OpenAI chat endpoint, Gemini voice with a
// Gemini chat endpoint (detected by base-URL host, so a Gemini key is never
// sent to OpenAI or vice versa). ok=false means a voice key must be set.
func (a AISettings) VoiceAPIKey() (key string, ok bool) {
	if k := strings.TrimSpace(a.Voice.APIKey); k != "" {
		return k, true
	}
	if a.Chat.Provider != "openai_compatible" || strings.TrimSpace(a.Chat.APIKey) == "" {
		return "", false
	}
	host := ""
	if u, err := url.Parse(strings.TrimSpace(a.Chat.BaseURL)); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	switch a.Voice.Provider {
	case "openai":
		if host == "api.openai.com" {
			return a.Chat.APIKey, true
		}
	case "gemini":
		if host == "generativelanguage.googleapis.com" {
			return a.Chat.APIKey, true
		}
	}
	return "", false
}

// AICaps are the per-user monthly/daily limits for one subscription tier.
// MonthlyUSDCents is the estimated-cost ceiling across all AI features.
type AICaps struct {
	ChatMonthly     int `json:"chat_monthly"`
	ChatDaily       int `json:"chat_daily"`
	WritingMonthly  int `json:"writing_monthly"`
	PronMonthly     int `json:"pron_monthly"`
	VoiceMonthlyMin int `json:"voice_monthly_min"`
	VoiceDailyMin   int `json:"voice_daily_min"`
	MonthlyUSDCents int `json:"monthly_usd_cents"`
}

// AICapsByTier groups caps for the free, premium and pro tiers.
type AICapsByTier struct {
	Free    AICaps `json:"free"`
	Premium AICaps `json:"premium"`
	Pro     AICaps `json:"pro"`
}

// ForTier returns the caps for "free" | "premium" | "pro" (default free).
func (c AICapsByTier) ForTier(tier string) AICaps {
	switch tier {
	case "premium":
		return c.Premium
	case "pro":
		return c.Pro
	default:
		return c.Free
	}
}

// AISettings is the whole admin-managed AI-coach configuration. It lives in
// the settings record so every value can change live from the admin panel.
type AISettings struct {
	Enabled         bool             `json:"enabled"`
	ExplanationLang string           `json:"explanation_lang"` // "target" | "native"
	EnglishAccent   string           `json:"english_accent"`   // "en-US" | "en-GB"
	Chat            AIProviderConfig `json:"chat"`
	Writing         AIProviderConfig `json:"writing"`
	Fallback        AIProviderConfig `json:"fallback"`
	Pron            AIPronConfig     `json:"pron"`
	Voice           AIVoiceConfig    `json:"voice"`
	// ProxyURL routes every outbound AI provider call (chat, writing,
	// fallback, pronunciation, live voice) through an egress proxy:
	// http://, https:// or socks5://, optionally with user:pass. Empty =
	// direct. Needed when the server's country is unsupported by the
	// provider (403 unsupported_country_region_territory). Treated as a
	// secret because it may carry credentials.
	ProxyURL        string       `json:"proxy_url"`
	Caps            AICapsByTier `json:"caps"`
	Temperature     float64      `json:"temperature"`
	MaxHistoryTurns int          `json:"max_history_turns"`
}

// DefaultAISettings returns the seed AI configuration: stub providers,
// target-language-only explanations, and the agreed per-tier caps.
func DefaultAISettings() AISettings {
	stub := AIProviderConfig{Provider: "stub"}
	return AISettings{
		Enabled:         true,
		ExplanationLang: "target",
		EnglishAccent:   "en-US",
		Chat:            stub,
		Writing:         stub,
		Fallback:        stub,
		Pron:            AIPronConfig{Provider: "stub"},
		Voice:           AIVoiceConfig{Enabled: false, Provider: "gemini", SessionMaxMin: 15, IdleTimeoutSec: 60},
		Caps: AICapsByTier{
			Free:    AICaps{ChatMonthly: 60, ChatDaily: 10, WritingMonthly: 5, PronMonthly: 30, VoiceMonthlyMin: 5, VoiceDailyMin: 5, MonthlyUSDCents: 25},
			Premium: AICaps{ChatMonthly: 300, ChatDaily: 30, WritingMonthly: 30, PronMonthly: 200, VoiceMonthlyMin: 30, VoiceDailyMin: 10, MonthlyUSDCents: 150},
			Pro:     AICaps{ChatMonthly: 1000, ChatDaily: 60, WritingMonthly: 100, PronMonthly: 500, VoiceMonthlyMin: 90, VoiceDailyMin: 20, MonthlyUSDCents: 400},
		},
		Temperature:     0.4,
		MaxHistoryTurns: 12,
	}
}

// IsZero reports whether the AI block is entirely unset (e.g. a settings
// payload from a client that predates AI settings).
func (a AISettings) IsZero() bool { return a == AISettings{} }

// Normalize clamps invalid AI values back to sane defaults. Zero caps are
// kept (an admin may deliberately disable a feature for a tier); negatives
// fall back to the tier default.
func (a *AISettings) Normalize() {
	d := DefaultAISettings()
	if a.ExplanationLang != "target" && a.ExplanationLang != "native" {
		a.ExplanationLang = d.ExplanationLang
	}
	if a.EnglishAccent != "en-US" && a.EnglishAccent != "en-GB" {
		a.EnglishAccent = d.EnglishAccent
	}
	for _, p := range []*AIProviderConfig{&a.Chat, &a.Writing, &a.Fallback} {
		p.Provider = strings.TrimSpace(p.Provider)
		if p.Provider != "stub" && p.Provider != "openai_compatible" {
			p.Provider = "stub"
		}
		p.BaseURL = strings.TrimSpace(p.BaseURL)
		p.Model = strings.TrimSpace(p.Model)
	}
	a.Pron.Provider = strings.TrimSpace(a.Pron.Provider)
	switch a.Pron.Provider {
	case "stub", "azure", "http", "gemini", "openai":
	default:
		a.Pron.Provider = "stub"
	}
	a.ProxyURL = strings.TrimSpace(a.ProxyURL)
	a.Pron.AzureRegion = strings.TrimSpace(a.Pron.AzureRegion)
	a.Pron.HTTPURL = strings.TrimSpace(a.Pron.HTTPURL)
	a.Pron.BaseURL = strings.TrimSpace(a.Pron.BaseURL)
	a.Pron.Model = strings.TrimSpace(a.Pron.Model)
	if a.Voice.Provider != "gemini" && a.Voice.Provider != "openai" {
		a.Voice.Provider = d.Voice.Provider
	}
	a.Voice.Model = strings.TrimSpace(a.Voice.Model)
	a.Voice.APIKey = strings.TrimSpace(a.Voice.APIKey)
	if a.Voice.SessionMaxMin <= 0 {
		a.Voice.SessionMaxMin = d.Voice.SessionMaxMin
	}
	if a.Voice.IdleTimeoutSec <= 0 {
		a.Voice.IdleTimeoutSec = d.Voice.IdleTimeoutSec
	}
	normalizeCaps := func(c *AICaps, def AICaps) {
		fields := []struct {
			v   *int
			def int
		}{
			{&c.ChatMonthly, def.ChatMonthly}, {&c.ChatDaily, def.ChatDaily},
			{&c.WritingMonthly, def.WritingMonthly}, {&c.PronMonthly, def.PronMonthly},
			{&c.VoiceMonthlyMin, def.VoiceMonthlyMin}, {&c.VoiceDailyMin, def.VoiceDailyMin},
			{&c.MonthlyUSDCents, def.MonthlyUSDCents},
		}
		for _, f := range fields {
			if *f.v < 0 {
				*f.v = f.def
			}
		}
	}
	normalizeCaps(&a.Caps.Free, d.Caps.Free)
	normalizeCaps(&a.Caps.Premium, d.Caps.Premium)
	normalizeCaps(&a.Caps.Pro, d.Caps.Pro)
	if a.Temperature < 0 || a.Temperature > 2 {
		a.Temperature = d.Temperature
	}
	if a.MaxHistoryTurns <= 0 {
		a.MaxHistoryTurns = d.MaxHistoryTurns
	}
	if a.MaxHistoryTurns > 100 {
		a.MaxHistoryTurns = 100
	}
}

// Masked returns a copy with every stored secret replaced by SecretMask
// (empty stays empty). Safe to send to the admin panel.
func (s Settings) Masked() Settings {
	mask := func(v string) string {
		if v == "" {
			return ""
		}
		return SecretMask
	}
	s.AI.Chat.APIKey = mask(s.AI.Chat.APIKey)
	s.AI.Writing.APIKey = mask(s.AI.Writing.APIKey)
	s.AI.Fallback.APIKey = mask(s.AI.Fallback.APIKey)
	s.AI.Pron.AzureKey = mask(s.AI.Pron.AzureKey)
	s.AI.Pron.HTTPKey = mask(s.AI.Pron.HTTPKey)
	s.AI.Pron.APIKey = mask(s.AI.Pron.APIKey)
	s.AI.Voice.APIKey = mask(s.AI.Voice.APIKey)
	s.AI.ProxyURL = mask(s.AI.ProxyURL)
	return s
}

// MergeSecrets restores stored secrets wherever the incoming value is empty
// or the mask, so saving the admin form never wipes a key the admin did not
// retype. A genuinely new key replaces the stored one.
func (a *AISettings) MergeSecrets(stored AISettings) {
	keep := func(incoming, old string) string {
		if incoming == "" || incoming == SecretMask {
			return old
		}
		return incoming
	}
	a.Chat.APIKey = keep(a.Chat.APIKey, stored.Chat.APIKey)
	a.Writing.APIKey = keep(a.Writing.APIKey, stored.Writing.APIKey)
	a.Fallback.APIKey = keep(a.Fallback.APIKey, stored.Fallback.APIKey)
	a.Pron.AzureKey = keep(a.Pron.AzureKey, stored.Pron.AzureKey)
	a.Pron.HTTPKey = keep(a.Pron.HTTPKey, stored.Pron.HTTPKey)
	a.Pron.APIKey = keep(a.Pron.APIKey, stored.Pron.APIKey)
	a.Voice.APIKey = keep(a.Voice.APIKey, stored.Voice.APIKey)
	a.ProxyURL = keep(a.ProxyURL, stored.ProxyURL)
}
