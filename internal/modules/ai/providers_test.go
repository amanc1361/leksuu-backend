package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leksuu/platform/internal/shared/providererr"
)

func TestOpenAIProviderErrorCarriesStatusAndSnippet(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: sk-secret"}}`))
	}))
	defer server.Close()
	p := openAIProvider{baseURL: server.URL, model: "m", apiKey: "sk-secret", client: server.Client()}
	_, _, err := p.Complete(context.Background(), "system", "user", 800)
	if err == nil {
		t.Fatal("expected error")
	}
	if providererr.Status(err) != 401 {
		t.Fatalf("status = %d, err = %v", providererr.Status(err), err)
	}
	if !strings.Contains(err.Error(), "Incorrect API key") || strings.Contains(err.Error(), "sk-secret") {
		t.Fatalf("snippet must surface message but redact key: %v", err)
	}
}

func TestOpenAIProviderCapturesUsageAndCapsOutput(t *testing.T) {
	var payload map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("payload not JSON: %v", err)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"reply\":\"hi\"}"}}],` +
			`"usage":{"prompt_tokens":1200,"completion_tokens":150,"total_tokens":1350}}`))
	}))
	defer server.Close()
	p := openAIProvider{baseURL: server.URL, model: "m", apiKey: "k", client: server.Client()}
	out, usage, err := p.Complete(context.Background(), "system", "user", 800)
	if err != nil {
		t.Fatal(err)
	}
	if out == "" || !usage.Reported || usage.PromptTokens != 1200 || usage.CompletionTokens != 150 || usage.TotalTokens != 1350 {
		t.Fatalf("usage not captured: out=%q usage=%+v", out, usage)
	}
	// Non-OpenAI host (Gemini compat / self-hosted): max_tokens field.
	if payload["max_tokens"] != float64(800) {
		t.Fatalf("payload max_tokens = %v, want 800", payload["max_tokens"])
	}
	if _, present := payload["max_completion_tokens"]; present {
		t.Fatal("both cap fields sent; OpenAI-class endpoints reject max_tokens")
	}
}

func TestMaxTokensFieldByHost(t *testing.T) {
	if got := maxTokensField("api.openai.com"); got != "max_completion_tokens" {
		t.Fatalf("openai host field = %q", got)
	}
	if got := maxTokensField("res.openai.azure.com"); got != "max_completion_tokens" {
		t.Fatalf("azure openai host field = %q", got)
	}
	if got := maxTokensField("generativelanguage.googleapis.com"); got != "max_tokens" {
		t.Fatalf("gemini host field = %q", got)
	}
}
