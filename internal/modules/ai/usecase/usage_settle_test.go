package usecase

import (
	"context"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	airepo "github.com/leksuu/platform/internal/modules/ai/repo"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
)

func settleTestService() (*Service, *airepo.MemoryUsageRepo) {
	svc := NewService(fakeProvider{out: `{"reply":"hi"}`})
	svc.SetSettingsProvider(staticSettings{settingsdomain.DefaultAISettings()})
	repo := airepo.NewMemoryUsageRepo()
	svc.SetUsageRepository(repo)
	svc.clock = func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }
	return svc, repo
}

// Reserve with the flat estimate, settle with real usage: the ledger ends
// at the priced real cost, counts the call once, and records tokens+model.
func TestReserveSettleRecordsRealUsage(t *testing.T) {
	ctx := context.Background()
	svc, repo := settleTestService()
	res, err := svc.ReserveQuota(ctx, "u1", "premium", domain.FeatureChat, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	// Real usage cheaper than the estimate: 600 in / 100 out
	// = 600*1.75 + 100*14 = 2450 micro, delta = 2450-4200 = -1750.
	res.Settle(ctx, "openai", "gpt-5.2", domain.TokenUsage{
		PromptTokens: 600, CompletionTokens: 100, TotalTokens: 700, Reported: true,
	})
	res.Release() // must be a no-op after settle

	month, err := repo.TotalsSince(ctx, "u1", monthStartUTC(svc.clock()))
	if err != nil {
		t.Fatal(err)
	}
	if month.Counts[domain.FeatureChat] != 1 {
		t.Fatalf("chat count = %d, want 1 (settlement must not double-count)", month.Counts[domain.FeatureChat])
	}
	if month.EstCostMicroUSD != 2450 {
		t.Fatalf("ledger cost = %d micro, want priced real usage 2450", month.EstCostMicroUSD)
	}
	events := repo.Events()
	if len(events) != 2 {
		t.Fatalf("want reservation+settlement rows, got %d: %+v", len(events), events)
	}
	settle := events[1]
	if settle.Units != 0 || settle.Provider != "openai" || settle.Model != "gpt-5.2" ||
		settle.PromptTokens != 600 || settle.CompletionTokens != 100 || settle.TotalTokens != 700 {
		t.Fatalf("bad settlement row %+v", settle)
	}
	byFeature, err := svc.UsageByFeature(ctx, 30)
	if err != nil || len(byFeature) != 1 || byFeature[0].TotalTokens != 700 || byFeature[0].Count != 1 {
		t.Fatalf("admin totals wrong: %+v err=%v", byFeature, err)
	}
}

// No usage reported: the flat estimate stands, attribution still recorded.
func TestReserveSettleWithoutUsageKeepsEstimate(t *testing.T) {
	ctx := context.Background()
	svc, repo := settleTestService()
	res, err := svc.ReserveQuota(ctx, "u1", "premium", domain.FeatureWriting, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	res.Settle(ctx, "openai", "gpt-5.2", domain.TokenUsage{})
	month, _ := repo.TotalsSince(ctx, "u1", monthStartUTC(svc.clock()))
	if month.EstCostMicroUSD != domain.CostWritingMicroUSD || month.Counts[domain.FeatureWriting] != 1 {
		t.Fatalf("estimate must stand: %+v", month)
	}
	if ev := repo.Events(); len(ev) != 2 || ev[1].Model != "gpt-5.2" || ev[1].EstCostMicroUSD != 0 {
		t.Fatalf("bad settlement row %+v", ev)
	}
}

// Release first wins over a later settle.
func TestReserveReleaseThenSettleIsNoop(t *testing.T) {
	ctx := context.Background()
	svc, repo := settleTestService()
	res, err := svc.ReserveQuota(ctx, "u1", "premium", domain.FeatureChat, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	res.Release()
	res.Settle(ctx, "openai", "gpt-5.2", domain.TokenUsage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20, Reported: true})
	month, _ := repo.TotalsSince(ctx, "u1", monthStartUTC(svc.clock()))
	if month.Counts[domain.FeatureChat] != 0 || month.EstCostMicroUSD != 0 {
		t.Fatalf("released reservation must net to zero: %+v", month)
	}
}

// The fallback provider's usage is what settles when the primary fails.
func TestFallbackUsageSettles(t *testing.T) {
	ctx := context.Background()
	cfg := settingsdomain.DefaultAISettings()
	cfg.Chat = settingsdomain.AIProviderConfig{Provider: "openai_compatible", BaseURL: "https://a.test", Model: "primary"}
	cfg.Fallback = settingsdomain.AIProviderConfig{Provider: "openai_compatible", BaseURL: "https://b.test", Model: "backup"}
	svc, repo := settleTestService()
	svc.SetSettingsProvider(staticSettings{cfg})
	backupUsage := domain.TokenUsage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100, Reported: true}
	svc.SetProviderFactory(func(c settingsdomain.AIProviderConfig, _ float64, _ string) Provider {
		if c.Model == "primary" {
			return failingProvider{name: "openai:primary"}
		}
		return fakeProvider{out: `{"reply":"from backup"}`, usage: backupUsage}
	})
	res, err := svc.ReserveQuota(ctx, "u1", "premium", domain.FeatureChat, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	rep, provider, usage, err := svc.Chat(ctx, domain.ChatInput{
		Messages: []domain.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil || rep.Reply != "from backup" {
		t.Fatalf("fallback chat failed: %v %+v", err, rep)
	}
	prov, model := SplitProviderName(provider)
	res.Settle(ctx, prov, model, usage)
	events := repo.Events()
	settle := events[len(events)-1]
	if settle.TotalTokens != 1100 {
		t.Fatalf("fallback usage not settled: %+v", settle)
	}
	// 1000*1.75 + 100*14 = 3150 micro real cost.
	month, _ := repo.TotalsSince(ctx, "u1", monthStartUTC(svc.clock()))
	if month.EstCostMicroUSD != 3150 {
		t.Fatalf("ledger cost = %d, want fallback-priced 3150", month.EstCostMicroUSD)
	}
}

// Chat and writing completions carry their output caps to the provider.
type capRecordingProvider struct{ maxTokens *int }

func (capRecordingProvider) Name() string { return "rec" }
func (p capRecordingProvider) Complete(_ context.Context, _, _ string, maxTokens int) (string, domain.TokenUsage, error) {
	*p.maxTokens = maxTokens
	return `{"reply":"hi","corrected":"x","cefr":"A1","score":80,"summary":"s","issues":[]}`, domain.TokenUsage{}, nil
}

func TestChatWritingOutputCaps(t *testing.T) {
	var got int
	svc := NewService(capRecordingProvider{maxTokens: &got})
	if _, _, _, err := svc.Chat(context.Background(), domain.ChatInput{
		Messages: []domain.ChatMessage{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got != 800 {
		t.Fatalf("chat maxTokens = %d, want 800", got)
	}
	if _, _, _, err := svc.WritingFeedback(context.Background(), domain.WritingInput{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if got != 1200 {
		t.Fatalf("writing maxTokens = %d, want 1200", got)
	}
}
