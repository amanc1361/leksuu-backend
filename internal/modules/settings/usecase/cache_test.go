package usecase

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/modules/settings/repo"
)

// countingRepo wraps the memory repo and counts reads, so cache behaviour is
// observable. external simulates a change made outside this process.
type countingRepo struct {
	inner *repo.MemorySettingsRepo
	gets  atomic.Int64
}

func (r *countingRepo) Get(ctx context.Context) (*domain.Settings, error) {
	r.gets.Add(1)
	return r.inner.Get(ctx)
}

func (r *countingRepo) Save(ctx context.Context, s *domain.Settings) error {
	return r.inner.Save(ctx, s)
}

func TestSettingsCacheTTLAndInvalidation(t *testing.T) {
	ctx := context.Background()
	cr := &countingRepo{inner: repo.NewMemorySettingsRepo()}
	svc := NewService(cr)
	now := time.Now()
	svc.now = func() time.Time { return now }

	if _, err := svc.Get(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AISettings(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Pricing(ctx); err != nil {
		t.Fatal(err)
	}
	_ = svc.RoomJoinWindowMin(ctx)
	if got := cr.gets.Load(); got != 1 {
		t.Fatalf("repo reads within TTL = %d, want 1", got)
	}

	// A change made outside this process is invisible until the TTL lapses.
	ext := domain.Defaults()
	ext.FreeDailyLimit = 9
	if err := cr.inner.Save(ctx, &ext); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Get(ctx); got.FreeDailyLimit == 9 {
		t.Fatal("external change visible before TTL expiry")
	}
	now = now.Add(settingsTTL + time.Second)
	if got, _ := svc.Get(ctx); got.FreeDailyLimit != 9 {
		t.Fatalf("after TTL: FreeDailyLimit = %d, want 9", got.FreeDailyLimit)
	}

	// Update applies immediately (no TTL wait) and does not need a re-read.
	in := domain.Defaults()
	in.FreeDailyLimit = 7
	if _, err := svc.Update(ctx, in); err != nil {
		t.Fatal(err)
	}
	before := cr.gets.Load()
	if got, _ := svc.Get(ctx); got.FreeDailyLimit != 7 {
		t.Fatalf("after Update: FreeDailyLimit = %d, want 7", got.FreeDailyLimit)
	}
	if cr.gets.Load() != before {
		t.Fatal("Get after Update hit the repo instead of the refreshed cache")
	}

	// Mutating a returned copy must not poison the cache.
	got, _ := svc.Get(ctx)
	got.FreeDailyLimit = 12345
	got.AI.Chat.APIKey = "mutated"
	again, _ := svc.Get(ctx)
	if again.FreeDailyLimit == 12345 || again.AI.Chat.APIKey == "mutated" {
		t.Fatal("caller mutation leaked into the settings cache")
	}
}

func TestSettingsCacheConcurrent(t *testing.T) {
	ctx := context.Background()
	cr := &countingRepo{inner: repo.NewMemorySettingsRepo()}
	svc := NewService(cr)
	svc.SetPlans(repo.NewMemoryPlanRepo())

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if _, err := svc.Get(ctx); err != nil {
					t.Error(err)
					return
				}
				if _, err := svc.Pricing(ctx); err != nil {
					t.Error(err)
					return
				}
				if n == 0 && j%10 == 0 {
					in := domain.Defaults()
					in.FreeDailyLimit = j
					if _, err := svc.Update(ctx, in); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestPlansCacheInvalidatedOnWrite(t *testing.T) {
	ctx := context.Background()
	svc := NewService(repo.NewMemorySettingsRepo())
	svc.SetPlans(repo.NewMemoryPlanRepo())

	pr, err := svc.Pricing(ctx)
	if err != nil || len(pr.CoursePlans) == 0 {
		t.Fatalf("pricing plans: %+v err=%v", pr, err)
	}
	// A plan written through the service is visible at once.
	err = svc.UpsertPlan(ctx, domain.Plan{
		Product: domain.ProductCourses, ID: "weekly", Title: "هفتگی",
		AmountToman: 29000, Days: 7, Position: 0, Active: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pr, _ = svc.Pricing(ctx)
	found := false
	for _, p := range pr.CoursePlans {
		if p.ID == "weekly" {
			found = true
		}
	}
	if !found {
		t.Fatalf("new plan not in pricing after UpsertPlan: %+v", pr.CoursePlans)
	}
	if err := svc.DeletePlan(ctx, domain.ProductCourses, "weekly"); err != nil {
		t.Fatal(err)
	}
	pr, _ = svc.Pricing(ctx)
	for _, p := range pr.CoursePlans {
		if p.ID == "weekly" {
			t.Fatal("deleted plan still in pricing")
		}
	}
}
