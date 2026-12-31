package pronunciation

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"

	aidomain "github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/providererr"
)

// llmScorer scores pronunciation with an audio-capable LLM (Gemini or OpenAI)
// through an OpenAI-compatible chat-completions endpoint. The model hears the
// recording, transcribes it, and returns a strict-JSON assessment. Scores are
// model estimates, not calibrated phoneme measurements like Azure's.
type llmScorer struct {
	provider string // "gemini" | "openai"
	baseURL  string
	model    string
	apiKey   string
	client   *http.Client
}

const (
	defaultGeminiBaseURL = "https://generativelanguage.googleapis.com/v1beta/openai/"
	defaultOpenAIBaseURL = "https://api.openai.com/v1"
	defaultGeminiModel   = "gemini-3.8-flash"
	defaultOpenAIModel   = "gpt-audio-1.5"
)

// newLLMScorer applies provider defaults for empty base URL / model.
func newLLMScorer(provider, baseURL, model, apiKey string, client *http.Client) llmScorer {
	baseURL = strings.TrimSpace(baseURL)
	model = strings.TrimSpace(model)
	if provider == "openai" {
		if baseURL == "" {
			baseURL = defaultOpenAIBaseURL
		}
		if model == "" {
			model = defaultOpenAIModel
		}
	} else {
		provider = "gemini"
		if baseURL == "" {
			baseURL = defaultGeminiBaseURL
		}
		if model == "" {
			model = defaultGeminiModel
		}
	}
	return llmScorer{provider: provider, baseURL: baseURL, model: model, apiKey: apiKey, client: client}
}

func (p llmScorer) Name() string { return p.provider + ":" + p.model }

// Available reports whether the scorer is configured enough to run; without
// an API key the service surfaces pronunciation.unavailable, like the stub.
func (p llmScorer) Available() bool { return strings.TrimSpace(p.apiKey) != "" }

const llmPronSystemPrompt = `You are a strict pronunciation assessor for a language learner. ` +
	`You will hear a recording of the learner saying an expected phrase. ` +
	`Transcribe exactly what you hear, then score how accurately each word of the expected phrase was pronounced. ` +
	`Respond with STRICT JSON only — no markdown, no commentary. Schema: ` +
	`{"overall":number,"transcript":string,"words":[{"word":string,"score":number}],` +
	`"accuracy":number,"fluency":number,"feedback":[{"dimension":string,"message":string,"word":string}]}. ` +
	`All scores are integers 0-100. "words" must contain every word of the expected phrase, in order. ` +
	`Be strict: a word that is missing, replaced, or clearly mispronounced scores below 50. ` +
	`Feedback messages must be short and written in the target language.`

func pronLanguageName(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "de":
		return "German"
	case "fr":
		return "French"
	case "tr":
		return "Turkish (Istanbul)"
	default:
		return "English"
	}
}

func (p llmScorer) Score(ctx context.Context, in domain.ScoreInput) (*domain.Assessment, aidomain.TokenUsage, error) {
	a, usage, err := p.score(ctx, in)
	if err != nil {
		providererr.Log(ctx, "pron", p.provider, p.model, err)
	}
	return a, usage, err
}

// maxTokensPron caps the assessment JSON output; a runaway reply is billed
// in full (audit-infra #12).
const maxTokensPron = 800

func (p llmScorer) score(ctx context.Context, in domain.ScoreInput) (*domain.Assessment, aidomain.TokenUsage, error) {
	if !p.Available() {
		return nil, aidomain.TokenUsage{}, apperr.New("pronunciation.unavailable", apperr.KindConflict)
	}
	url := strings.TrimRight(p.baseURL, "/") + "/chat/completions"
	if u, err := neturl.Parse(url); err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, aidomain.TokenUsage{}, apperr.ErrBadRequest
	}
	userText := fmt.Sprintf(
		"Target language: %s. Expected phrase: %q. Listen to the recording, transcribe what the learner actually said, "+
			"and score the pronunciation of every word of the expected phrase.",
		pronLanguageName(in.Lang), in.Expected)
	payload := map[string]any{
		"model":       p.model,
		"temperature": 0,
		// OpenAI's current models reject "max_tokens" (they require
		// "max_completion_tokens"); Gemini's OpenAI-compatible endpoint
		// accepts "max_tokens".
		maxTokensField(p.provider): maxTokensPron,
		"messages": []map[string]any{
			{"role": "system", "content": llmPronSystemPrompt},
			{"role": "user", "content": []map[string]any{
				{"type": "text", "text": userText},
				{"type": "input_audio", "input_audio": map[string]any{
					"data":   base64.StdEncoding.EncodeToString(in.Audio),
					"format": "wav",
				}},
			}},
		},
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, aidomain.TokenUsage{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, aidomain.TokenUsage{}, providererr.Wrap(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 400 {
		return nil, aidomain.TokenUsage{}, providererr.HTTP(resp.StatusCode, data, p.apiKey)
	}
	a, err := parseLLMAssessment(data)
	// Usage is returned even when the assessment is unusable: the tokens
	// were billed either way.
	return a, aidomain.ParseTokenUsage(data), err
}

// parseLLMAssessment extracts the model's JSON assessment from a
// chat-completions response, tolerating code fences around the JSON.
func parseLLMAssessment(data []byte) (*domain.Assessment, error) {
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &out) != nil || len(out.Choices) == 0 {
		return nil, apperr.New("pronunciation.bad_output", apperr.KindValidation)
	}
	content := strings.TrimSpace(out.Choices[0].Message.Content)
	content = strings.TrimPrefix(content, "```json")
	content = strings.TrimPrefix(content, "```")
	content = strings.TrimSuffix(content, "```")
	if i := strings.IndexByte(content, '{'); i >= 0 {
		if j := strings.LastIndexByte(content, '}'); j >= i {
			content = content[i : j+1]
		}
	}
	var shape map[string]json.RawMessage
	if json.Unmarshal([]byte(content), &shape) != nil || shape["overall"] == nil || string(shape["overall"]) == "null" {
		return nil, apperr.New("pronunciation.bad_output", apperr.KindValidation)
	}
	var a domain.Assessment
	if err := json.Unmarshal([]byte(content), &a); err != nil {
		return nil, apperr.New("pronunciation.bad_output", apperr.KindValidation)
	}
	return &a, nil
}

// maxTokensField picks the output-cap field name the provider accepts
// (see the ai module's host-based equivalent).
func maxTokensField(provider string) string {
	if provider == "openai" {
		return "max_completion_tokens"
	}
	return "max_tokens"
}
