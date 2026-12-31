package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"regexp"
	"strings"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/providererr"
)

// stubProvider returns deterministic content so the whole pipeline runs and is
// testable without any model server (dev / CI / before a GPU exists).
type stubProvider struct{}

func (stubProvider) Name() string { return "stub" }

func (stubProvider) Complete(_ context.Context, system, _ string, _ int) (string, domain.TokenUsage, error) {
	if strings.Contains(system, "writing coach") {
		return `{"corrected":"I go to the cafe. I drink coffee.","cefr":"A1","score":78,` +
			`"summary":"Good writing! I fixed a few small mistakes.",` +
			`"issues":[{"original":"I goes","suggestion":"I go","explanation":"With \"I\", use the simple form of the verb."}]}`, domain.TokenUsage{}, nil
	}
	if strings.Contains(system, "conversation tutor") {
		// Target-language only: the stub never returns a translation.
		return `{"reply":"Nice! What food do you like?"}`, domain.TokenUsage{}, nil
	}
	if strings.Contains(system, "translator") {
		return "ترجمهٔ نمونه", domain.TokenUsage{}, nil
	}
	if strings.Contains(system, "JSON array") {
		return `[` +
			`{"lemma":"hello","meaning":"سلام","example":"Hello, how are you?"},` +
			`{"lemma":"thanks","meaning":"ممنون","example":"Thanks for your help."},` +
			`{"lemma":"water","meaning":"آب","example":"I drink water every day."}]`, domain.TokenUsage{}, nil
	}
	return `{"title":"A Day at the Cafe",` +
		`"story":"I go to a cafe. I drink coffee. The coffee is hot. I am happy.",` +
		`"story_translation":"به یک کافه می‌روم. قهوه می‌نوشم. قهوه داغ است. خوشحالم.",` +
		`"pov_questions":["Where do I go?","What do I drink?"],` +
		`"exercises":[` +
		`{"kind":"mcq","prompt":"What do I drink?","options":["coffee","tea","water"],"answer":"coffee"},` +
		`{"kind":"true_false","prompt":"The coffee is cold.","answer":"false"},` +
		`{"kind":"fill_blank","prompt":"I drink ___.","answer":"coffee"}]}`, domain.TokenUsage{}, nil
}

// openAIProvider calls any OpenAI-compatible chat endpoint (vLLM, Ollama, etc.).
// baseURL should point at the API root that exposes /chat/completions.
type openAIProvider struct {
	baseURL     string
	model       string
	apiKey      string
	temperature float64
	noThink     bool // append /no_think so reasoning models (Qwen3) return the answer directly
	client      *http.Client
}

// thinkRe matches a <think>...</think> reasoning block some models inline.
var thinkRe = regexp.MustCompile(`(?s)<think>.*?</think>`)

// stripThink removes any inlined reasoning block and trims the rest.
func stripThink(s string) string {
	return strings.TrimSpace(thinkRe.ReplaceAllString(s, ""))
}

func (p openAIProvider) Name() string { return "openai:" + p.model }

func (p openAIProvider) Complete(ctx context.Context, system, user string, maxTokens int) (string, domain.TokenUsage, error) {
	url := strings.TrimRight(p.baseURL, "/") + "/chat/completions"
	parsed, err := neturl.Parse(url)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", domain.TokenUsage{}, apperr.ErrBadRequest
	}
	u := user
	if p.noThink {
		// Qwen3 (and other Ollama "thinking" models) disable reasoning on this hint;
		// non-thinking models simply ignore it.
		u = user + "\n\n/no_think"
	}
	payload := map[string]any{
		"model":       p.model,
		"temperature": p.temperature,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": u},
		},
	}
	if maxTokens > 0 {
		payload[maxTokensField(parsed.Host)] = maxTokens
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return "", domain.TokenUsage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", domain.TokenUsage{}, providererr.Wrap(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return "", domain.TokenUsage{}, providererr.HTTP(resp.StatusCode, data, p.apiKey)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &out) != nil || len(out.Choices) == 0 {
		return "", domain.ParseTokenUsage(data), providererr.Wrap(fmt.Errorf("ai provider: unexpected response: %s", providererr.Snippet(data, p.apiKey)))
	}
	return stripThink(out.Choices[0].Message.Content), domain.ParseTokenUsage(data), nil
}

// maxTokensField picks the output-cap field name the endpoint accepts.
// OpenAI's current models (gpt-5.x class, incl. Azure OpenAI deployments)
// reject "max_tokens" and require "max_completion_tokens"; Gemini's
// OpenAI-compatible endpoint and self-hosted servers (vLLM/Ollama) accept
// "max_tokens". Sending the wrong name is a 400, so choose by host.
func maxTokensField(host string) string {
	host = strings.ToLower(host)
	if host == "api.openai.com" || strings.HasSuffix(host, ".openai.azure.com") {
		return "max_completion_tokens"
	}
	return "max_tokens"
}
