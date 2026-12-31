package domain

import "testing"

func TestParseTokenUsageOpenAIShape(t *testing.T) {
	u := ParseTokenUsage([]byte(`{"choices":[],"usage":{"prompt_tokens":1200,"completion_tokens":150,"total_tokens":1350}}`))
	if !u.Reported || u.PromptTokens != 1200 || u.CompletionTokens != 150 || u.TotalTokens != 1350 {
		t.Fatalf("unexpected usage %+v", u)
	}
	// Typical chat turn prices exactly at the recalibrated unit estimate.
	cost, ok := u.CostMicroUSD(FeatureChat)
	if !ok || cost != CostChatTurnMicroUSD {
		t.Fatalf("chat cost = %d ok=%v, want %d", cost, ok, CostChatTurnMicroUSD)
	}
}

func TestParseTokenUsageGeminiCompatAndAliases(t *testing.T) {
	// Gemini's OpenAI-compatible endpoint returns the same usage shape;
	// some compatible endpoints use input/output token names and omit total.
	u := ParseTokenUsage([]byte(`{"usage":{"input_tokens":800,"output_tokens":500}}`))
	if !u.Reported || u.TotalTokens != 1300 {
		t.Fatalf("unexpected usage %+v", u)
	}
	cost, ok := u.CostMicroUSD(FeatureWriting)
	if !ok || cost != CostWritingMicroUSD {
		t.Fatalf("writing cost = %d ok=%v, want %d", cost, ok, CostWritingMicroUSD)
	}
}

func TestParseTokenUsageAbsent(t *testing.T) {
	for _, body := range []string{`{}`, `{"usage":null}`, `{"usage":{"prompt_tokens":0,"completion_tokens":0}}`, `not json`} {
		u := ParseTokenUsage([]byte(body))
		if u.Reported {
			t.Fatalf("body %s: usage must be unreported, got %+v", body, u)
		}
		if _, ok := u.CostMicroUSD(FeatureChat); ok {
			t.Fatalf("body %s: unreported usage must not price", body)
		}
	}
}

func TestPronCostNeedsModalitySplit(t *testing.T) {
	// Lump-sum pron usage cannot be priced: audio input is ~13x text input.
	lump := TokenUsage{PromptTokens: 400, CompletionTokens: 200, TotalTokens: 600, Reported: true}
	if _, ok := lump.CostMicroUSD(FeaturePron); ok {
		t.Fatal("pron usage without modality split must not price")
	}
	split := ParseTokenUsage([]byte(`{"usage":{"prompt_tokens":400,"completion_tokens":200,"total_tokens":600,` +
		`"prompt_tokens_details":{"audio_tokens":100,"text_tokens":300},` +
		`"completion_tokens_details":{"audio_tokens":0,"text_tokens":200}}}`))
	cost, ok := split.CostMicroUSD(FeaturePron)
	if !ok || cost != CostPronMicroUSD {
		t.Fatalf("pron cost = %d ok=%v, want %d", cost, ok, CostPronMicroUSD)
	}
}
