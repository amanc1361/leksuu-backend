package usecase

import (
	"context"
	"hash/fnv"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
)

// featureCostMicroUSD is the estimated cost of one unit of a feature.
func featureCostMicroUSD(feature string) int64 {
	switch feature {
	case domain.FeatureChat:
		return domain.CostChatTurnMicroUSD
	case domain.FeatureWriting:
		return domain.CostWritingMicroUSD
	case domain.FeaturePron:
		return domain.CostPronMicroUSD
	case domain.FeatureVoice:
		return domain.CostVoiceMinuteMicroUSD
	}
	return 0
}

func monthStartUTC(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func dayStartUTC(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// CheckQuota enforces the admin-configured per-user caps for one feature
// before a billable call: monthly/daily counts (calendar month/day, UTC)
// plus the monthly estimated-cost ceiling across all features. Tier is
// "free" | "premium" | "pro". Without a usage ledger wired, no caps apply.
func (s *Service) CheckQuota(ctx context.Context, userID, tier, feature string) error {
	if s.usage == nil || userID == "" {
		return nil
	}
	cfg := s.aiConfig(ctx)
	caps := cfg.Caps.ForTier(tier)
	now := s.clock()
	month, err := s.usage.TotalsSince(ctx, userID, monthStartUTC(now))
	if err != nil {
		return err
	}
	if month.EstCostMicroUSD >= int64(caps.MonthlyUSDCents)*10000 {
		return ErrQuotaExceeded
	}
	day, err := s.usage.TotalsSince(ctx, userID, dayStartUTC(now))
	if err != nil {
		return err
	}
	switch feature {
	case domain.FeatureChat:
		if month.Counts[feature] >= caps.ChatMonthly || day.Counts[feature] >= caps.ChatDaily {
			return ErrQuotaExceeded
		}
	case domain.FeatureWriting:
		if month.Counts[feature] >= caps.WritingMonthly {
			return ErrQuotaExceeded
		}
	case domain.FeaturePron:
		if month.Counts[feature] >= caps.PronMonthly {
			return ErrQuotaExceeded
		}
	case domain.FeatureVoice:
		if month.Units[feature] >= caps.VoiceMonthlyMin || day.Units[feature] >= caps.VoiceDailyMin {
			return ErrQuotaExceeded
		}
	}
	return nil
}

func (s *Service) userLock(userID string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(userID))
	return &s.quotaLocks[h.Sum32()%uint32(len(s.quotaLocks))]
}

// reservation implements domain.Reservation against the usage ledger.
// Release appends a compensating negative event; Settle appends a
// settlement row (units 0) with provider/model, real token counts and the
// cost delta vs the reserved estimate (delta 0 when usage is unreported or
// unpriceable — the estimate stands). First of the two wins.
type reservation struct {
	svc      *Service
	userID   string
	feature  string
	provider string
	units    int
	estimate int64 // micro-USD reserved
	once     sync.Once
}

// Release undoes the reservation after a provider failure.
func (r *reservation) Release() {
	if r == nil || r.svc == nil {
		return
	}
	r.once.Do(func() {
		_ = r.svc.usage.Record(context.Background(), domain.UsageEvent{
			UserID:          r.userID,
			Feature:         r.feature,
			Provider:        r.provider,
			Units:           -r.units,
			EstCostMicroUSD: -r.estimate,
			CreatedAt:       r.svc.clock().UTC(),
		})
	})
}

// Settle records the real outcome of the call: answering provider/model
// (provider falls back to the reserved name when empty), token counts, and
// the cost adjustment vs the reserved estimate. Best-effort like all
// ledger writes: a failure never fails the learner's request.
func (r *reservation) Settle(_ context.Context, provider, model string, usage domain.TokenUsage) {
	if r == nil || r.svc == nil {
		return
	}
	r.once.Do(func() {
		if provider == "" {
			provider = r.provider
		}
		var delta int64
		if actual, ok := usage.CostMicroUSD(r.feature); ok {
			delta = actual - r.estimate
		}
		// Background context: the ledger row must land even if the
		// learner's connection dropped after the provider answered.
		_ = r.svc.usage.Record(context.Background(), domain.UsageEvent{
			UserID:           r.userID,
			Feature:          r.feature,
			Provider:         provider,
			Model:            model,
			Units:            0,
			EstCostMicroUSD:  delta,
			PromptTokens:     usage.PromptTokens,
			CompletionTokens: usage.CompletionTokens,
			TotalTokens:      usage.TotalTokens,
			CreatedAt:        r.svc.clock().UTC(),
		})
	})
}

// ReserveQuota atomically (per user, per process) checks the caps and
// records the usage event (flat unit estimate) BEFORE the billable provider
// call, so concurrent requests cannot all pass the check and overshoot. The
// caller must then Settle the reservation with the provider's reported
// usage, or Release it if the call failed before consuming anything.
// Without a ledger wired, caps do not apply and the reservation is a no-op.
func (s *Service) ReserveQuota(ctx context.Context, userID, tier, feature, provider string, units int) (domain.Reservation, error) {
	if s.usage == nil || userID == "" {
		return domain.NoopReservation{}, nil
	}
	if units <= 0 {
		units = 1
	}
	mu := s.userLock(userID)
	mu.Lock()
	defer mu.Unlock()
	if err := s.CheckQuota(ctx, userID, tier, feature); err != nil {
		return domain.NoopReservation{}, err
	}
	s.RecordUsage(ctx, userID, feature, provider, units)
	return &reservation{
		svc:      s,
		userID:   userID,
		feature:  feature,
		provider: provider,
		units:    units,
		estimate: featureCostMicroUSD(feature) * int64(units),
	}, nil
}

// RecordUsage appends one billable call to the ledger (best-effort: a
// ledger failure never fails the learner's request).
func (s *Service) RecordUsage(ctx context.Context, userID, feature, provider string, units int) {
	if s.usage == nil || userID == "" {
		return
	}
	if units <= 0 {
		units = 1
	}
	_ = s.usage.Record(ctx, domain.UsageEvent{
		UserID:          userID,
		Feature:         feature,
		Provider:        provider,
		Units:           units,
		EstCostMicroUSD: featureCostMicroUSD(feature) * int64(units),
		CreatedAt:       s.clock().UTC(),
	})
}

// UsageByFeature returns admin-report totals over the last N days.
func (s *Service) UsageByFeature(ctx context.Context, days int) ([]domain.FeatureTotals, error) {
	if days <= 0 {
		days = 30
	}
	if s.usage == nil {
		return []domain.FeatureTotals{}, nil
	}
	since := s.clock().UTC().AddDate(0, 0, -days)
	out, err := s.usage.TotalsByFeature(ctx, since)
	if out == nil {
		out = []domain.FeatureTotals{}
	}
	return out, err
}

// VoiceConfigView is what GET /ai/voice/config returns to the frontend.
type VoiceConfigView struct {
	Enabled           bool   `json:"enabled"`
	Provider          string `json:"provider"`
	Model             string `json:"model"`
	SessionMaxMin     int    `json:"session_max_min"`
	IdleTimeoutSec    int    `json:"idle_timeout_sec"`
	RemainingMinMonth int    `json:"remaining_min_month"`
	RemainingMinDay   int    `json:"remaining_min_day"`
}

// VoiceConfig resolves live voice settings (model with provider default
// applied) plus the user's remaining voice minutes for their tier.
func (s *Service) VoiceConfig(ctx context.Context, userID, tier string) VoiceConfigView {
	cfg := s.aiConfig(ctx)
	caps := cfg.Caps.ForTier(tier)
	remainingMonth := caps.VoiceMonthlyMin
	remainingDay := caps.VoiceDailyMin
	if s.usage != nil && userID != "" {
		if month, err := s.usage.TotalsSince(ctx, userID, monthStartUTC(s.clock())); err == nil {
			remainingMonth -= month.Units[domain.FeatureVoice]
		}
		if day, err := s.usage.TotalsSince(ctx, userID, dayStartUTC(s.clock())); err == nil {
			remainingDay -= day.Units[domain.FeatureVoice]
		}
	}
	if remainingMonth < 0 {
		remainingMonth = 0
	}
	if remainingDay < 0 {
		remainingDay = 0
	}
	_, keyOK := cfg.VoiceAPIKey()
	return VoiceConfigView{
		// Enabled only when a session could actually start: switched on
		// AND a provider key resolves, so the frontend never offers a
		// button that can only fail with provider_error.
		Enabled:           cfg.Enabled && cfg.Voice.Enabled && keyOK,
		Provider:          cfg.Voice.Provider,
		Model:             cfg.VoiceModel(),
		SessionMaxMin:     cfg.Voice.SessionMaxMin,
		IdleTimeoutSec:    cfg.Voice.IdleTimeoutSec,
		RemainingMinMonth: remainingMonth,
		RemainingMinDay:   remainingDay,
	}
}

// SplitProviderName splits a provider's Name() ("openai:gpt-5.2",
// "gemini:gemini-3.8-flash", "stub", "azure") into provider and model for
// the ledger's separate columns.
func SplitProviderName(name string) (provider, model string) {
	for i := 0; i < len(name); i++ {
		if name[i] == ':' {
			return name[:i], name[i+1:]
		}
	}
	return name, ""
}
