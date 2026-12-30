package ai

import (
	"context"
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
	_, err := p.Complete(context.Background(), "system", "user")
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
