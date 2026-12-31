package domain

import "encoding/json"

// usageBlock mirrors the OpenAI-compatible "usage" object returned by
// chat-completions endpoints (OpenAI, Gemini's OpenAI-compatible endpoint,
// and most self-hosted servers). input_tokens/output_tokens are accepted as
// aliases some compatible endpoints emit instead of prompt/completion.
type usageBlock struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	TotalTokens      int `json:"total_tokens"`
	PromptDetails    *struct {
		AudioTokens int `json:"audio_tokens"`
		TextTokens  int `json:"text_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionDetails *struct {
		AudioTokens int `json:"audio_tokens"`
		TextTokens  int `json:"text_tokens"`
	} `json:"completion_tokens_details"`
}

// ParseTokenUsage extracts the usage block from a chat-completions response
// body. A missing or unusable block yields TokenUsage{Reported: false};
// callers then fall back to the flat unit estimate.
func ParseTokenUsage(data []byte) TokenUsage {
	var out struct {
		Usage *usageBlock `json:"usage"`
	}
	if json.Unmarshal(data, &out) != nil || out.Usage == nil {
		return TokenUsage{}
	}
	b := out.Usage
	u := TokenUsage{
		PromptTokens:     b.PromptTokens,
		CompletionTokens: b.CompletionTokens,
		TotalTokens:      b.TotalTokens,
		Reported:         true,
	}
	if u.PromptTokens == 0 {
		u.PromptTokens = b.InputTokens
	}
	if u.CompletionTokens == 0 {
		u.CompletionTokens = b.OutputTokens
	}
	if b.PromptDetails != nil {
		u.PromptAudioTokens = b.PromptDetails.AudioTokens
		u.PromptTextTokens = b.PromptDetails.TextTokens
	}
	if b.CompletionDetails != nil {
		u.CompletionAudioTokens = b.CompletionDetails.AudioTokens
		u.CompletionTextTokens = b.CompletionDetails.TextTokens
	}
	u.Normalize()
	return u
}
