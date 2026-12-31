package usecase

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	airepo "github.com/leksuu/platform/internal/modules/ai/repo"
	"github.com/leksuu/platform/internal/modules/ai/voice"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
)

func voiceService(cfg settingsdomain.AISettings) (*Service, *airepo.MemoryUsageRepo) {
	svc := NewService(fakeProvider{out: `{}`})
	svc.SetSettingsProvider(staticSettings{cfg})
	repo := airepo.NewMemoryUsageRepo()
	svc.SetUsageRepository(repo)
	return svc, repo
}

func voiceCfg() settingsdomain.AISettings {
	cfg := settingsdomain.DefaultAISettings()
	cfg.Voice.Enabled = true
	cfg.Voice.Provider = "gemini"
	cfg.Voice.APIKey = "voice-key"
	cfg.Voice.SessionMaxMin = 15
	// premium: 30 min/month, 10 min/day by default
	return cfg
}

func TestPrepareVoiceReservesMinOfSessionAndRemaining(t *testing.T) {
	ctx := context.Background()
	svc, repo := voiceService(voiceCfg())
	// 25 of 30 monthly minutes already used -> 5 remain (daily cap 10).
	svc.RecordUsage(ctx, "u1", domain.FeatureVoice, "gemini", 25)
	// Move that usage to last week so only the monthly cap binds: record
	// again on a fresh user instead for the daily-bound case below.
	plan, err := svc.PrepareVoiceSession(ctx, "u2", "premium")
	if err != nil {
		t.Fatal(err)
	}
	if plan.ReservedMin != 10 { // daily cap binds before session max 15
		t.Fatalf("reserved = %d, want 10 (daily cap)", plan.ReservedMin)
	}
	if plan.RemainingMin != 10 || plan.MaxDuration != 10*time.Minute {
		t.Fatalf("plan = %+v", plan)
	}
	if plan.Config.Provider != "gemini" || plan.Config.Model != settingsdomain.DefaultVoiceModelGemini || plan.Config.APIKey != "voice-key" {
		t.Fatalf("config = %+v", plan.Config)
	}
	// Busy: second concurrent session for the same user is rejected,
	// another user is fine.
	if _, err := svc.PrepareVoiceSession(ctx, "u2", "premium"); !errors.Is(err, ErrVoiceBusy) {
		t.Fatalf("want voice_busy, got %v", err)
	}
	other, err := svc.PrepareVoiceSession(ctx, "u3", "premium")
	if err != nil {
		t.Fatal(err)
	}
	other.Settle(0, domain.TokenUsage{})

	// Settle after 90 seconds: charged 2 minutes, 8 released.
	remaining := plan.Settle(90*time.Second, domain.TokenUsage{PromptTokens: 100, CompletionTokens: 120, TotalTokens: 220, Reported: true})
	if remaining != 8 {
		t.Fatalf("remaining after settle = %d, want 8", remaining)
	}
	month, _ := repo.TotalsSince(ctx, "u2", monthStartUTC(time.Now()))
	if month.Units[domain.FeatureVoice] != 2 {
		t.Fatalf("ledger voice units = %d, want 2", month.Units[domain.FeatureVoice])
	}
	// Cost prorated: 90s at 28800/min = 43200 micro-USD.
	if month.EstCostMicroUSD != 43200 {
		t.Fatalf("ledger cost = %d, want 43200", month.EstCostMicroUSD)
	}
	// Slot freed: the user can start again.
	again, err := svc.PrepareVoiceSession(ctx, "u2", "premium")
	if err != nil {
		t.Fatal(err)
	}
	again.Settle(0, domain.TokenUsage{})
	// Double settle is a no-op.
	again.Settle(600*time.Second, domain.TokenUsage{})
	month, _ = repo.TotalsSince(ctx, "u2", monthStartUTC(time.Now()))
	if month.Units[domain.FeatureVoice] != 2 {
		t.Fatalf("double settle charged: units = %d", month.Units[domain.FeatureVoice])
	}
}

func TestPrepareVoiceMonthlyCapBinds(t *testing.T) {
	ctx := context.Background()
	cfg := voiceCfg()
	cfg.Caps.Premium.VoiceDailyMin = 30
	svc, _ := voiceService(cfg)
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	svc.clock = func() time.Time { return now }
	// Usage earlier this month (not today): 27 of 30 used.
	repo := svc.usage.(*airepo.MemoryUsageRepo)
	_ = repo.Record(ctx, domain.UsageEvent{
		UserID: "u1", Feature: domain.FeatureVoice, Provider: "gemini",
		Units: 27, EstCostMicroUSD: 27 * domain.CostVoiceMinuteMicroUSD,
		CreatedAt: now.AddDate(0, 0, -5),
	})
	plan, err := svc.PrepareVoiceSession(ctx, "u1", "premium")
	if err != nil {
		t.Fatal(err)
	}
	if plan.ReservedMin != 3 || plan.RemainingMin != 3 {
		t.Fatalf("reserved/remaining = %d/%d, want 3/3 (monthly cap)", plan.ReservedMin, plan.RemainingMin)
	}
	plan.Settle(0, domain.TokenUsage{})
}

func TestPrepareVoiceRejections(t *testing.T) {
	ctx := context.Background()

	disabled := voiceCfg()
	disabled.Voice.Enabled = false
	svc, _ := voiceService(disabled)
	if _, err := svc.PrepareVoiceSession(ctx, "u1", "premium"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("voice disabled: want ai.disabled, got %v", err)
	}
	disabled.Voice.Enabled = true
	disabled.Enabled = false
	svc, _ = voiceService(disabled)
	if _, err := svc.PrepareVoiceSession(ctx, "u1", "premium"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("ai disabled: want ai.disabled, got %v", err)
	}

	// Enabled but no resolvable key (chat is stub, no voice key).
	noKey := voiceCfg()
	noKey.Voice.APIKey = ""
	svc, _ = voiceService(noKey)
	if _, err := svc.PrepareVoiceSession(ctx, "u1", "premium"); !errors.Is(err, ErrVoiceNotConfigured) {
		t.Fatalf("no key: want provider_error, got %v", err)
	}

	// Quota exhausted (daily).
	svc, _ = voiceService(voiceCfg())
	svc.RecordUsage(ctx, "u1", domain.FeatureVoice, "gemini", 10)
	if _, err := svc.PrepareVoiceSession(ctx, "u1", "premium"); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("daily quota: want quota_exceeded, got %v", err)
	}

	// USD ceiling reached blocks voice too.
	cfg := voiceCfg()
	cfg.Caps.Premium.MonthlyUSDCents = 1 // $0.01
	svc, _ = voiceService(cfg)
	svc.RecordUsage(ctx, "u1", domain.FeatureChat, "stub", 3) // 12600 micro > 10000
	if _, err := svc.PrepareVoiceSession(ctx, "u1", "premium"); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("usd ceiling: want quota_exceeded, got %v", err)
	}
}

func TestVoiceSettleZeroReleasesEverything(t *testing.T) {
	ctx := context.Background()
	svc, repo := voiceService(voiceCfg())
	plan, err := svc.PrepareVoiceSession(ctx, "u1", "premium")
	if err != nil {
		t.Fatal(err)
	}
	if remaining := plan.Settle(0, domain.TokenUsage{}); remaining != 10 {
		t.Fatalf("remaining = %d, want 10 (full release)", remaining)
	}
	month, _ := repo.TotalsSince(ctx, "u1", monthStartUTC(time.Now()))
	if month.Units[domain.FeatureVoice] != 0 || month.EstCostMicroUSD != 0 {
		t.Fatalf("ledger after release: units=%d cost=%d, want 0/0",
			month.Units[domain.FeatureVoice], month.EstCostMicroUSD)
	}
	events := repo.Events()
	if len(events) != 2 || events[0].Units != 10 || events[1].Units != -10 {
		t.Fatalf("events = %+v, want reserve +10 then compensating -10", events)
	}
}

// fakeVoiceSession is a voice.Session stub for the admin test probe.
type fakeVoiceSession struct{ closed bool }

func (f *fakeVoiceSession) SendAudio([]byte) error     { return nil }
func (f *fakeVoiceSession) Events() <-chan voice.Event { return make(chan voice.Event) }
func (f *fakeVoiceSession) Usage() domain.TokenUsage   { return domain.TokenUsage{} }
func (f *fakeVoiceSession) Close() error               { f.closed = true; return nil }

func TestAdminTestVoiceFeature(t *testing.T) {
	ctx := context.Background()
	svc, _ := voiceService(voiceCfg())
	var gotCfg voice.Config
	var gotParams voice.Params
	sess := &fakeVoiceSession{}
	svc.voiceDial = func(_ context.Context, cfg voice.Config, params voice.Params) (voice.Session, error) {
		gotCfg, gotParams = cfg, params
		return sess, nil
	}
	res, err := svc.TestProvider(ctx, domain.FeatureVoice)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Provider != "gemini" || res.Model != settingsdomain.DefaultVoiceModelGemini {
		t.Fatalf("result = %+v", res)
	}
	if gotCfg.APIKey != "voice-key" || gotParams.Greet {
		t.Fatalf("dial cfg=%+v params=%+v (probe must not greet)", gotCfg, gotParams)
	}
	if !sess.closed {
		t.Fatal("probe session not closed")
	}

	// No key configured: clear admin-facing error, no dial.
	noKey := voiceCfg()
	noKey.Voice.APIKey = ""
	svc, _ = voiceService(noKey)
	svc.voiceDial = func(context.Context, voice.Config, voice.Params) (voice.Session, error) {
		t.Fatal("must not dial without a key")
		return nil, nil
	}
	res, err = svc.TestProvider(ctx, domain.FeatureVoice)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Error == "" {
		t.Fatalf("result = %+v, want failure with explanation", res)
	}
}
