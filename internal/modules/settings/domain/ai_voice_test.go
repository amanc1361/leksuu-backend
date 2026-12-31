package domain

import "testing"

func TestVoiceModelDefaults(t *testing.T) {
	ai := DefaultAISettings() // gemini, no model
	if got := ai.VoiceModel(); got != DefaultVoiceModelGemini {
		t.Fatalf("gemini default model = %q", got)
	}
	ai.Voice.Provider = "openai"
	if got := ai.VoiceModel(); got != DefaultVoiceModelOpenAI {
		t.Fatalf("openai default model = %q", got)
	}
	ai.Voice.Model = "custom-realtime"
	if got := ai.VoiceModel(); got != "custom-realtime" {
		t.Fatalf("admin model overridden: %q", got)
	}
}

func TestVoiceAPIKeyResolution(t *testing.T) {
	chat := func(base string) AIProviderConfig {
		return AIProviderConfig{Provider: "openai_compatible", BaseURL: base, Model: "m", APIKey: "chat-key"}
	}
	cases := []struct {
		name    string
		mutate  func(*AISettings)
		wantKey string
		wantOK  bool
	}{
		{"dedicated voice key wins", func(a *AISettings) {
			a.Voice.Provider = "openai"
			a.Voice.APIKey = "voice-key"
			a.Chat = chat("https://generativelanguage.googleapis.com/v1beta/openai/")
		}, "voice-key", true},
		{"openai voice reuses openai chat key", func(a *AISettings) {
			a.Voice.Provider = "openai"
			a.Chat = chat("https://api.openai.com/v1")
		}, "chat-key", true},
		{"gemini voice reuses gemini chat key", func(a *AISettings) {
			a.Voice.Provider = "gemini"
			a.Chat = chat("https://generativelanguage.googleapis.com/v1beta/openai/")
		}, "chat-key", true},
		{"openai voice must not reuse gemini chat key", func(a *AISettings) {
			a.Voice.Provider = "openai"
			a.Chat = chat("https://generativelanguage.googleapis.com/v1beta/openai/")
		}, "", false},
		{"gemini voice must not reuse openai chat key", func(a *AISettings) {
			a.Voice.Provider = "gemini"
			a.Chat = chat("https://api.openai.com/v1")
		}, "", false},
		{"stub chat has no reusable key", func(a *AISettings) {
			a.Voice.Provider = "gemini"
		}, "", false},
		{"self-hosted chat key is not reused", func(a *AISettings) {
			a.Voice.Provider = "openai"
			a.Chat = chat("https://llm.example.test/v1")
		}, "", false},
	}
	for _, tc := range cases {
		ai := DefaultAISettings()
		tc.mutate(&ai)
		key, ok := ai.VoiceAPIKey()
		if key != tc.wantKey || ok != tc.wantOK {
			t.Errorf("%s: VoiceAPIKey = (%q, %v), want (%q, %v)", tc.name, key, ok, tc.wantKey, tc.wantOK)
		}
	}
}

func TestVoiceAPIKeyMaskAndMerge(t *testing.T) {
	stored := Defaults()
	stored.AI.Voice.APIKey = "secret-voice"
	if masked := stored.Masked(); masked.AI.Voice.APIKey != SecretMask {
		t.Fatalf("voice api key not masked: %q", masked.AI.Voice.APIKey)
	}
	// Masked/empty saves keep the stored key; a new key replaces it.
	incoming := DefaultAISettings()
	incoming.Voice.APIKey = SecretMask
	incoming.MergeSecrets(stored.AI)
	if incoming.Voice.APIKey != "secret-voice" {
		t.Fatalf("masked save wiped voice key: %q", incoming.Voice.APIKey)
	}
	incoming.Voice.APIKey = ""
	incoming.MergeSecrets(stored.AI)
	if incoming.Voice.APIKey != "secret-voice" {
		t.Fatalf("empty save wiped voice key: %q", incoming.Voice.APIKey)
	}
	incoming.Voice.APIKey = "new-voice-key"
	incoming.MergeSecrets(stored.AI)
	if incoming.Voice.APIKey != "new-voice-key" {
		t.Fatalf("new voice key not kept: %q", incoming.Voice.APIKey)
	}
}
