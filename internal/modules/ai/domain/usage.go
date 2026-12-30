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

// Estimated cost per unit in micro-dollars (1 USD = 1_000_000), from the
// plan's unit economics. Estimates only — they drive caps, not billing.
const (
	CostChatTurnMicroUSD    = 1350  // ~$0.00135 per chat turn
	CostWritingMicroUSD     = 2320  // ~$0.00232 per writing check
	CostPronMicroUSD        = 900   // ~$0.0009 per pronunciation score
	CostVoiceMinuteMicroUSD = 11500 // ~$0.0115 per live-voice minute
)

// UsageEvent is one billable AI call.
type UsageEvent struct {
	UserID          string
	Feature         string
	Provider        string
	Units           int
	EstCostMicroUSD int64
	CreatedAt       time.Time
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
	Feature         string `json:"feature"`
	Count           int64  `json:"count"`
	Units           int64  `json:"units"`
	EstCostMicroUSD int64  `json:"est_cost_micro_usd"`
}

// UsageRepository persists the AI usage ledger.
type UsageRepository interface {
	Record(ctx context.Context, e UsageEvent) error
	// TotalsSince aggregates one user's events at/after since.
	TotalsSince(ctx context.Context, userID string, since time.Time) (UsageTotals, error)
	// TotalsByFeature aggregates all users' events at/after since.
	TotalsByFeature(ctx context.Context, since time.Time) ([]FeatureTotals, error)
}
