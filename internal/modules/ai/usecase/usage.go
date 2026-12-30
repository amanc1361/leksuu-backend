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

// ReserveQuota atomically (per user, per process) checks the caps and
// records the usage event BEFORE the billable provider call, so concurrent
// requests cannot all pass the check and overshoot. The returned release
// function must be called if the provider call fails: it appends a
// compensating negative event. On success, do nothing — the reservation is
// the ledger entry. Without a ledger wired, caps do not apply.
func (s *Service) ReserveQuota(ctx context.Context, userID, tier, feature, provider string, units int) (release func(), err error) {
	release = func() {}
	if s.usage == nil || userID == "" {
		return release, nil
	}
	if units <= 0 {
		units = 1
	}
	mu := s.userLock(userID)
	mu.Lock()
	defer mu.Unlock()
	if err := s.CheckQuota(ctx, userID, tier, feature); err != nil {
		return release, err
	}
	s.RecordUsage(ctx, userID, feature, provider, units)
	var once sync.Once
	release = func() {
		once.Do(func() {
			_ = s.usage.Record(context.Background(), domain.UsageEvent{
				UserID:          userID,
				Feature:         feature,
				Provider:        provider,
				Units:           -units,
				EstCostMicroUSD: -featureCostMicroUSD(feature) * int64(units),
				CreatedAt:       s.clock().UTC(),
			})
		})
	}
	return release, nil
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
}

// VoiceConfig resolves live voice settings plus the user's remaining
// monthly voice minutes for their tier.
func (s *Service) VoiceConfig(ctx context.Context, userID, tier string) VoiceConfigView {
	cfg := s.aiConfig(ctx)
	remaining := cfg.Caps.ForTier(tier).VoiceMonthlyMin
	if s.usage != nil && userID != "" {
		if month, err := s.usage.TotalsSince(ctx, userID, monthStartUTC(s.clock())); err == nil {
			remaining -= month.Units[domain.FeatureVoice]
		}
	}
	if remaining < 0 {
		remaining = 0
	}
	return VoiceConfigView{
		Enabled:           cfg.Enabled && cfg.Voice.Enabled,
		Provider:          cfg.Voice.Provider,
		Model:             cfg.Voice.Model,
		SessionMaxMin:     cfg.Voice.SessionMaxMin,
		IdleTimeoutSec:    cfg.Voice.IdleTimeoutSec,
		RemainingMinMonth: remaining,
	}
}
