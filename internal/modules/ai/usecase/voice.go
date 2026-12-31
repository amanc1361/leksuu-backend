package usecase

import (
	"context"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/ai/voice"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
)

// Voice session errors, mapped by the relay to protocol error frames.
var (
	// ErrVoiceBusy: the user already has a live voice session.
	ErrVoiceBusy = apperr.New("ai.voice_busy", apperr.KindConflict)
	// ErrVoiceNotConfigured: voice is enabled but no usable key resolves
	// (dedicated voice key empty and the chat key is another family).
	ErrVoiceNotConfigured = apperr.New("ai.provider_error", apperr.KindConflict)
)

// VoicePlan is one prepared live-voice session: provider config resolved,
// the user's single-session slot claimed, and the session minutes reserved
// in the usage ledger. The relay dials the provider with Config, runs the
// session for at most MaxDuration, then calls Settle exactly once with the
// actual elapsed seconds (0 when the provider never became ready, which
// releases the whole reservation).
type VoicePlan struct {
	Config       voice.Config
	MaxDuration  time.Duration
	IdleTimeout  time.Duration
	RemainingMin int // min(month, day) remaining before this session
	ReservedMin  int

	svc     *Service
	userID  string
	tier    string
	caps    settingsdomain.AICaps
	once    sync.Once
	settled int // remaining minutes after settle
}

// resolveVoiceConfig turns admin settings into a provider Config, or
// ErrVoiceNotConfigured when no key resolves for the chosen provider.
func resolveVoiceConfig(cfg settingsdomain.AISettings) (voice.Config, error) {
	key, ok := cfg.VoiceAPIKey()
	if !ok {
		return voice.Config{}, ErrVoiceNotConfigured
	}
	return voice.Config{
		Provider: cfg.Voice.Provider,
		Model:    cfg.VoiceModel(),
		APIKey:   key,
		ProxyURL: cfg.ProxyURL,
	}, nil
}

// PrepareVoiceSession gates and reserves one live-voice session:
// ai.enabled + voice.enabled, one concurrent session per user (in-process
// registry), monthly+daily voice-minute caps and the monthly USD ceiling
// checked BEFORE connecting, reserving min(session_max, remaining) minutes
// in the ledger so a concurrent session (or the next one) cannot overshoot.
// On any error nothing is claimed or reserved.
func (s *Service) PrepareVoiceSession(ctx context.Context, userID, tier string) (*VoicePlan, error) {
	cfg := s.aiConfig(ctx)
	if !cfg.Enabled || !cfg.Voice.Enabled {
		return nil, ErrDisabled
	}
	vcfg, err := resolveVoiceConfig(cfg)
	if err != nil {
		return nil, err
	}
	caps := cfg.Caps.ForTier(tier)

	// Claim the single-session slot first: busy beats quota in error
	// precedence, and the claim makes the reserve below race-free per user
	// together with the striped quota lock.
	s.voiceMu.Lock()
	if s.voiceActive == nil {
		s.voiceActive = map[string]struct{}{}
	}
	if _, busy := s.voiceActive[userID]; busy {
		s.voiceMu.Unlock()
		return nil, ErrVoiceBusy
	}
	s.voiceActive[userID] = struct{}{}
	s.voiceMu.Unlock()
	releaseClaim := func() {
		s.voiceMu.Lock()
		delete(s.voiceActive, userID)
		s.voiceMu.Unlock()
	}

	plan := &VoicePlan{
		Config:      vcfg,
		IdleTimeout: time.Duration(cfg.Voice.IdleTimeoutSec) * time.Second,
		svc:         s,
		userID:      userID,
		tier:        tier,
		caps:        caps,
	}

	if s.usage == nil || userID == "" {
		// No ledger wired: caps do not apply (same convention as chat).
		plan.ReservedMin = cfg.Voice.SessionMaxMin
		plan.RemainingMin = cfg.Voice.SessionMaxMin
		plan.MaxDuration = time.Duration(plan.ReservedMin) * time.Minute
		return plan, nil
	}

	mu := s.userLock(userID)
	mu.Lock()
	defer mu.Unlock()

	now := s.clock()
	month, err := s.usage.TotalsSince(ctx, userID, monthStartUTC(now))
	if err != nil {
		releaseClaim()
		return nil, err
	}
	day, err := s.usage.TotalsSince(ctx, userID, dayStartUTC(now))
	if err != nil {
		releaseClaim()
		return nil, err
	}
	remainingMonth := caps.VoiceMonthlyMin - month.Units[domain.FeatureVoice]
	remainingDay := caps.VoiceDailyMin - day.Units[domain.FeatureVoice]
	remaining := min(remainingMonth, remainingDay)
	ceiling := int64(caps.MonthlyUSDCents) * 10000
	if remaining <= 0 || month.EstCostMicroUSD >= ceiling {
		releaseClaim()
		return nil, ErrQuotaExceeded
	}
	reserve := min(cfg.Voice.SessionMaxMin, remaining)
	// Keep the reservation inside the USD ceiling too (one minute of
	// overshoot is tolerated, like one chat turn, when less than a minute
	// of budget remains but the ceiling is not yet reached).
	if affordable := int((ceiling - month.EstCostMicroUSD) / domain.CostVoiceMinuteMicroUSD); affordable >= 1 && affordable < reserve {
		reserve = affordable
	}
	if reserve <= 0 {
		releaseClaim()
		return nil, ErrQuotaExceeded
	}
	_ = s.usage.Record(ctx, domain.UsageEvent{
		UserID:          userID,
		Feature:         domain.FeatureVoice,
		Provider:        vcfg.Provider,
		Model:           vcfg.Model,
		Units:           reserve,
		EstCostMicroUSD: domain.CostVoiceMinuteMicroUSD * int64(reserve),
		CreatedAt:       now.UTC(),
	})
	plan.ReservedMin = reserve
	plan.RemainingMin = remaining
	plan.MaxDuration = time.Duration(reserve) * time.Minute
	return plan, nil
}

// Settle closes the plan after the session ends: it records the actual
// duration (charged minutes = ceil(duration/minute), cost prorated at the
// per-minute rate) as a compensating ledger entry against the
// reservation — releasing every unused minute, or the whole reservation
// when elapsed is 0 (provider never became ready / dial failure) —
// releases the single-session slot, and returns the user's remaining voice
// minutes (min of month/day) after charging. Provider-reported tokens ride
// the settlement row when available. Safe to call more than once; only the
// first call acts. Ledger writes are best-effort, like all usage writes.
func (p *VoicePlan) Settle(elapsed time.Duration, usage domain.TokenUsage) int {
	p.once.Do(func() {
		defer func() {
			p.svc.voiceMu.Lock()
			delete(p.svc.voiceActive, p.userID)
			p.svc.voiceMu.Unlock()
		}()
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed > p.MaxDuration {
			elapsed = p.MaxDuration
		}
		chargedMin := int((elapsed + time.Minute - 1) / time.Minute)
		if chargedMin > p.ReservedMin {
			chargedMin = p.ReservedMin
		}
		p.settled = p.RemainingMin - chargedMin
		if p.settled < 0 {
			p.settled = 0
		}
		if p.svc.usage == nil || p.userID == "" {
			return
		}
		reservedCost := domain.CostVoiceMinuteMicroUSD * int64(p.ReservedMin)
		actualCost := int64(float64(elapsed)/float64(time.Minute)*float64(domain.CostVoiceMinuteMicroUSD) + 0.5)
		if actualCost > reservedCost {
			actualCost = reservedCost
		}
		usage.Normalize()
		_ = p.svc.usage.Record(context.Background(), domain.UsageEvent{
			UserID:           p.userID,
			Feature:          domain.FeatureVoice,
			Provider:         p.Config.Provider,
			Model:            p.Config.Model,
			Units:            chargedMin - p.ReservedMin,
			EstCostMicroUSD:  actualCost - reservedCost,
			PromptTokens:     usage.PromptTokens,
			CompletionTokens: usage.CompletionTokens,
			TotalTokens:      usage.TotalTokens,
			CreatedAt:        p.svc.clock().UTC(),
		})
		// Recompute remaining from the ledger so the ended frame reflects
		// every charge, not just this session's arithmetic.
		now := p.svc.clock()
		month, errM := p.svc.usage.TotalsSince(context.Background(), p.userID, monthStartUTC(now))
		day, errD := p.svc.usage.TotalsSince(context.Background(), p.userID, dayStartUTC(now))
		if errM == nil && errD == nil {
			remaining := min(
				p.caps.VoiceMonthlyMin-month.Units[domain.FeatureVoice],
				p.caps.VoiceDailyMin-day.Units[domain.FeatureVoice],
			)
			if remaining < 0 {
				remaining = 0
			}
			p.settled = remaining
		}
	})
	return p.settled
}
