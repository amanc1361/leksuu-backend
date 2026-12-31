package usecase

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	airepo "github.com/leksuu/platform/internal/modules/ai/repo"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
)

// Concurrent reservations cannot overshoot the cap, and releasing a failed
// reservation returns the unit.
func TestReserveQuotaConcurrentAndRelease(t *testing.T) {
	ctx := context.Background()
	cfg := settingsdomain.DefaultAISettings()
	cfg.Caps.Free.ChatMonthly = 5
	cfg.Caps.Free.ChatDaily = 5
	cfg.Caps.Free.MonthlyUSDCents = 100
	svc := NewService(fakeProvider{out: `{"reply":"hi"}`})
	svc.SetSettingsProvider(staticSettings{cfg})
	svc.SetUsageRepository(airepo.NewMemoryUsageRepo())
	svc.clock = func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) }

	var wg sync.WaitGroup
	var mu sync.Mutex
	granted := 0
	var releases []domain.Reservation
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := svc.ReserveQuota(ctx, "u1", "free", domain.FeatureChat, "stub", 1)
			if err == nil {
				mu.Lock()
				granted++
				releases = append(releases, res)
				mu.Unlock()
			} else if !errors.Is(err, ErrQuotaExceeded) {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if granted != 5 {
		t.Fatalf("cap 5 but %d concurrent reservations granted", granted)
	}
	// Releasing one (provider failure) frees exactly one unit.
	releases[0].Release()
	releases[0].Release() // idempotent
	if _, err := svc.ReserveQuota(ctx, "u1", "free", domain.FeatureChat, "stub", 1); err != nil {
		t.Fatalf("released unit not reusable: %v", err)
	}
	if _, err := svc.ReserveQuota(ctx, "u1", "free", domain.FeatureChat, "stub", 1); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("want quota exceeded after refill, got %v", err)
	}
}
