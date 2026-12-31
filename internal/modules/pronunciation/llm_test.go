package pronunciation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
)

const llmFixture = `{"choices":[{"message":{"content":"` +
	"```json\\n" +
	`{\"overall\":82,\"transcript\":\"how are you\",\"words\":[{\"word\":\"How\",\"score\":90},{\"word\":\"are\",\"score\":85},{\"word\":\"you\",\"score\":70}],\"accuracy\":84,\"fluency\":80,\"feedback\":[{\"dimension\":\"vowel\",\"message\":\"Open the vowel in you.\",\"word\":\"you\"}]}` +
	"\\n```" + `"}}]}`

func TestLLMScorerRequestShapeAndParsing(t *testing.T) {
	audio := []byte("fake-wav-bytes")
	var gotAuth, gotPath string
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("payload not JSON: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(llmFixture))
	}))
	defer server.Close()

	scorer := newLLMScorer("gemini", server.URL+"/v1beta/openai/", "", "test-key", server.Client())
	if scorer.Name() != "gemini:"+defaultGeminiModel {
		t.Fatalf("unexpected name %q", scorer.Name())
	}
	if !scorer.Available() {
		t.Fatal("scorer with key must be available")
	}
	a, _, err := scorer.Score(context.Background(), domain.ScoreInput{Expected: "How are you?", Lang: "en", Audio: audio})
	if err != nil {
		t.Fatal(err)
	}
	if a.Overall != 82 || a.Transcript != "how are you" || len(a.Words) != 3 || a.Words[2].Score != 70 {
		t.Fatalf("unexpected assessment: %+v", a)
	}
	if a.Accuracy == nil || *a.Accuracy != 84 || a.Fluency == nil || *a.Fluency != 80 {
		t.Fatalf("accuracy/fluency not parsed: %+v", a)
	}
	if len(a.Feedback) != 1 || a.Feedback[0].Word != "you" {
		t.Fatalf("feedback not parsed: %+v", a.Feedback)
	}
	if gotAuth != "Bearer test-key" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	if !strings.HasSuffix(gotPath, "/chat/completions") {
		t.Fatalf("path = %q", gotPath)
	}
	if payload["model"] != defaultGeminiModel || payload["temperature"] != float64(0) {
		t.Fatalf("model/temperature wrong: %v %v", payload["model"], payload["temperature"])
	}
	messages, _ := payload["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("want system+user messages, got %d", len(messages))
	}
	user, _ := messages[1].(map[string]any)
	parts, _ := user["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("want text+input_audio parts, got %d", len(parts))
	}
	textPart, _ := parts[0].(map[string]any)
	if textPart["type"] != "text" || !strings.Contains(textPart["text"].(string), "How are you?") {
		t.Fatalf("text part wrong: %v", textPart)
	}
	audioPart, _ := parts[1].(map[string]any)
	if audioPart["type"] != "input_audio" {
		t.Fatalf("audio part type = %v", audioPart["type"])
	}
	inputAudio, _ := audioPart["input_audio"].(map[string]any)
	if inputAudio["format"] != "wav" {
		t.Fatalf("audio format = %v", inputAudio["format"])
	}
	decoded, err := base64.StdEncoding.DecodeString(inputAudio["data"].(string))
	if err != nil || string(decoded) != string(audio) {
		t.Fatalf("audio base64 does not round-trip: %v %q", err, decoded)
	}
}

func TestLLMScorerDefaultsAndUnavailableWithoutKey(t *testing.T) {
	g := newLLMScorer("gemini", "", "", "", http.DefaultClient)
	if g.baseURL != defaultGeminiBaseURL || g.model != defaultGeminiModel {
		t.Fatalf("gemini defaults wrong: %+v", g)
	}
	o := newLLMScorer("openai", "", "", "", http.DefaultClient)
	if o.baseURL != defaultOpenAIBaseURL || o.model != defaultOpenAIModel || o.Name() != "openai:"+defaultOpenAIModel {
		t.Fatalf("openai defaults wrong: %+v", o)
	}
	if g.Available() || o.Available() {
		t.Fatal("scorer without key must not be available")
	}
	_, _, err := g.Score(context.Background(), domain.ScoreInput{Expected: "hello", Lang: "en", Audio: []byte{1}})
	if err == nil || !strings.Contains(err.Error(), "pronunciation.unavailable") {
		t.Fatalf("want pronunciation.unavailable, got %v", err)
	}
}

func TestLLMScorerRejectsBadOutput(t *testing.T) {
	for _, body := range []string{`{}`, `{"choices":[]}`, `{"choices":[{"message":{"content":"no json here"}}]}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		scorer := newLLMScorer("openai", server.URL, "m", "k", server.Client())
		if _, _, err := scorer.Score(context.Background(), domain.ScoreInput{Expected: "hello", Audio: []byte{1}}); err == nil {
			t.Fatalf("body %s must error", body)
		}
		server.Close()
	}
}

type staticSettings struct{ cfg settingsdomain.AISettings }

func (s staticSettings) AISettings(context.Context) (settingsdomain.AISettings, error) {
	return s.cfg, nil
}

func TestScorerFactorySelectsLLMProviders(t *testing.T) {
	for provider, wantPrefix := range map[string]string{"gemini": "gemini:", "openai": "openai:"} {
		cfg := settingsdomain.DefaultAISettings()
		cfg.Pron = settingsdomain.AIPronConfig{Provider: provider, APIKey: "k"}
		m := New(Deps{Settings: staticSettings{cfg: cfg}})
		if name := m.Service().ProviderName(context.Background()); !strings.HasPrefix(name, wantPrefix) {
			t.Fatalf("provider %s: scorer name %q", provider, name)
		}
		if !m.Service().Available(context.Background()) {
			t.Fatalf("provider %s with key must be available", provider)
		}
		// Without a key the same provider reports unavailable, like the stub.
		cfg.Pron.APIKey = ""
		m = New(Deps{Settings: staticSettings{cfg: cfg}})
		if m.Service().Available(context.Background()) {
			t.Fatalf("provider %s without key must be unavailable", provider)
		}
		_, _, _, err := m.Service().Score(context.Background(), "u1", "", 0,
			domain.ScoreInput{Expected: "hello", Lang: "en", Audio: []byte{1}})
		if err == nil || !strings.Contains(err.Error(), "pronunciation.unavailable") {
			t.Fatalf("provider %s without key: want unavailable, got %v", provider, err)
		}
	}
}

func TestLLMScorerCapturesUsageAndCapsOutput(t *testing.T) {
	body := `{"choices":[{"message":{"content":"{\"overall\":82,\"transcript\":\"hi\",\"words\":[]}"}}],` +
		`"usage":{"prompt_tokens":400,"completion_tokens":200,"total_tokens":600,` +
		`"prompt_tokens_details":{"audio_tokens":100,"text_tokens":300},` +
		`"completion_tokens_details":{"audio_tokens":0,"text_tokens":200}}}`
	for _, tc := range []struct{ provider, wantField string }{
		{"gemini", "max_tokens"},
		{"openai", "max_completion_tokens"},
	} {
		var payload map[string]any
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &payload)
			_, _ = w.Write([]byte(body))
		}))
		scorer := newLLMScorer(tc.provider, server.URL, "m", "k", server.Client())
		_, usage, err := scorer.Score(context.Background(), domain.ScoreInput{Expected: "hi", Lang: "en", Audio: []byte{1}})
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !usage.Reported || usage.PromptAudioTokens != 100 || usage.PromptTextTokens != 300 || usage.TotalTokens != 600 {
			t.Fatalf("%s: usage not captured: %+v", tc.provider, usage)
		}
		if payload[tc.wantField] != float64(800) {
			t.Fatalf("%s: payload %s = %v, want 800", tc.provider, tc.wantField, payload[tc.wantField])
		}
	}
}
