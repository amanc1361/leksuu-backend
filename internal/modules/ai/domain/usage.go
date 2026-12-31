package domain

import (
	"context"
	"time"
)

// Billable AI features recorded in the usage ledger.
const (
	FeatureChat    = "chat"
	FeatureWriting = "writing"
	FeaturePron    = "pron"
	FeatureVoice   = "voice"
)

// Token price rates in micro-dollars per 1M tokens (1 USD = 1_000_000
// micro-USD), recalibrated 2026-12-31 to the OpenAI-class models production
// actually runs (audit-infra #11): gpt-5.2-class text at $1.75 input /
// $14.00 output per 1M tokens, and gpt-audio-1.5-class pronunciation at
// $2.50 text input / $10.00 text output / $32.00 audio input / $64.00 audio
// output per 1M tokens. These drive the per-user USD ceiling, not billing.
// If the admin switches a feature to a cheaper provider (e.g. Gemini), the
// ledger deliberately over-estimates: caps bite early, never late.
const (
	TextInputMicroUSDPer1M   = 1_750_000  // $1.75 / 1M input tokens (gpt-5.2 class)
	TextOutputMicroUSDPer1M  = 14_000_000 // $14.00 / 1M output tokens (gpt-5.2 class)
	PronTextInputMicroPer1M  = 2_500_000  // $2.50 / 1M text input tokens (gpt-audio class)
	PronTextOutputMicroPer1M = 10_000_000 // $10.00 / 1M text output tokens (gpt-audio class)
	AudioInputMicroPer1M     = 32_000_000 // $32.00 / 1M audio input tokens (gpt-audio class)
	AudioOutputMicroPer1M    = 64_000_000 // $64.00 / 1M audio output tokens (gpt-audio class)
)

// Estimated cost per unit in micro-dollars, used to reserve quota before a
// call and as the fallback when the provider response carries no usage
// block. Derived from the rates above at typical request sizes:
//   - chat turn: ~1200 input tokens (system + up to 12 history turns resent)
//   - ~150 output tokens = 1200*1.75 + 150*14 = 4200 micro-USD.
//   - writing check: ~800 input + ~500 output (feedback JSON)
//     = 800*1.75 + 500*14 = 8400 micro-USD.
//   - pronunciation score: ~300 text input + ~100 audio input tokens
//     (~5s phrase) + ~200 text output = 300*2.5 + 100*32 + 200*10
//     = 5950 micro-USD.
//   - voice minute: half-duplex conversation, ~300 audio input + ~300
//     audio output tokens = 300*32 + 300*64 = 28800 micro-USD.
const (
	CostChatTurnMicroUSD    = 4200  // ~$0.0042 per chat turn
	CostWritingMicroUSD     = 8400  // ~$0.0084 per writing check
	CostPronMicroUSD        = 5950  // ~$0.00595 per pronunciation score
	CostVoiceMinuteMicroUSD = 28800 // ~$0.0288 per live-voice minute
)

// TokenUsage is the provider-reported token consumption of one call, parsed
// from the OpenAI-compatible "usage" block (OpenAI and Gemini's
// OpenAI-compatible endpoint both return it). Reported is false when the
// response carried no usable usage; callers then keep the unit estimate.
type TokenUsage struct {
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	// Modality split, when the provider reports prompt/completion token
	// details (OpenAI audio models do). Zero when not reported.
	PromptAudioTokens     int
	PromptTextTokens      int
	CompletionAudioTokens int
	CompletionTextTokens  int
	Reported              bool
}

// Normalize fills TotalTokens from the parts when the provider omitted it
// and clears Reported when there is nothing usable.
func (u *TokenUsage) Normalize() {
	if u.PromptTokens < 0 {
		u.PromptTokens = 0
	}
	if u.CompletionTokens < 0 {
		u.CompletionTokens = 0
	}
	if u.TotalTokens <= 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	if u.TotalTokens <= 0 {
		u.Reported = false
	}
}

// HasModalitySplit reports whether prompt tokens are broken down into
// audio/text, which pronunciation pricing needs (audio input costs ~13x
// text input per token, so pricing the lump sum at either rate would be
// badly wrong).
func (u TokenUsage) HasModalitySplit() bool {
	return u.PromptAudioTokens > 0 || u.PromptTextTokens > 0
}

// CostMicroUSD prices reported usage for a feature at the rates above. The
// second result is false when the usage cannot be priced reliably (not
// reported, pronunciation without a modality split, voice) — the caller
// then keeps the flat unit estimate while still recording the token counts.
func (u TokenUsage) CostMicroUSD(feature string) (int64, bool) {
	if !u.Reported {
		return 0, false
	}
	// Rates are micro-USD per 1M tokens, i.e. rate/1e6 micro per token;
	// integer math with rounding to the nearest micro-dollar.
	price := func(tokens int, microPer1M int64) int64 {
		return (int64(tokens)*microPer1M + 500_000) / 1_000_000
	}
	switch feature {
	case FeatureChat, FeatureWriting:
		return price(u.PromptTokens, TextInputMicroUSDPer1M) +
			price(u.CompletionTokens, TextOutputMicroUSDPer1M), true
	case FeaturePron:
		if !u.HasModalitySplit() {
			return 0, false
		}
		// Completion split may be absent even when the prompt split is
		// present; pronunciation output is text JSON, so price any
		// unsplit completion remainder at the text output rate.
		textOut := u.CompletionTextTokens
		if rest := u.CompletionTokens - u.CompletionAudioTokens - textOut; rest > 0 {
			textOut += rest
		}
		return price(u.PromptAudioTokens, AudioInputMicroPer1M) +
			price(u.PromptTextTokens, PronTextInputMicroPer1M) +
			price(u.CompletionAudioTokens, AudioOutputMicroPer1M) +
			price(textOut, PronTextOutputMicroPer1M), true
	}
	return 0, false
}

// UsageEvent is one billable AI call. A reservation row (Units >= 1, flat
// estimate) is written before the provider call; after it, a settlement row
// (Units 0) carries the answering provider/model, the real token counts and
// the cost delta vs the estimate. A release row (negative Units/cost)
// compensates a reservation whose call failed before consuming anything.
type UsageEvent struct {
	UserID           string
	Feature          string
	Provider         string
	Model            string
	Units            int
	EstCostMicroUSD  int64
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	CreatedAt        time.Time
}

// UsageTotals aggregates one user's usage since a point in time: event
// counts per feature plus the total estimated cost.
type UsageTotals struct {
	Counts          map[string]int
	Units           map[string]int
	EstCostMicroUSD int64
}

// FeatureTotals is one row of the admin usage report.
type FeatureTotals struct {
	Feature          string `json:"feature"`
	Count            int64  `json:"count"`
	Units            int64  `json:"units"`
	EstCostMicroUSD  int64  `json:"est_cost_micro_usd"`
	PromptTokens     int64  `json:"prompt_tokens"`
	CompletionTokens int64  `json:"completion_tokens"`
	TotalTokens      int64  `json:"total_tokens"`
}

// UsageRepository persists the AI usage ledger.
type UsageRepository interface {
	Record(ctx context.Context, e UsageEvent) error
	// TotalsSince aggregates one user's events at/after since.
	TotalsSince(ctx context.Context, userID string, since time.Time) (UsageTotals, error)
	// TotalsByFeature aggregates all users' events at/after since.
	TotalsByFeature(ctx context.Context, since time.Time) ([]FeatureTotals, error)
}

// Reservation is one quota reservation made before a billable provider
// call. Exactly one of Release / Settle takes effect (first call wins):
//   - Release: the call failed before consuming anything — the reservation
//     is compensated back to the user's caps.
//   - Settle: the provider answered (even with unusable output — the
//     tokens were billed) — records the answering provider/model, the real
//     token counts, and the cost delta vs the reserved flat estimate. When
//     usage was not reported or cannot be priced reliably, the estimate
//     stands and only the attribution/tokens are recorded.
type Reservation interface {
	Release()
	Settle(ctx context.Context, provider, model string, usage TokenUsage)
}

// NoopReservation is returned when no usage ledger is wired (caps off).
type NoopReservation struct{}

func (NoopReservation) Release()                                           {}
func (NoopReservation) Settle(context.Context, string, string, TokenUsage) {}
