// Package repo holds the AI usage-ledger repositories (memory + Postgres).
package repo

import (
	"context"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
)

// MemoryUsageRepo keeps usage events in memory (dev / tests).
type MemoryUsageRepo struct {
	mu     sync.RWMutex
	events []domain.UsageEvent
}

func NewMemoryUsageRepo() *MemoryUsageRepo { return &MemoryUsageRepo{} }

func (r *MemoryUsageRepo) Record(_ context.Context, e domain.UsageEvent) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	if e.Units == 0 {
		e.Units = 1
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return nil
}

func (r *MemoryUsageRepo) TotalsSince(_ context.Context, userID string, since time.Time) (domain.UsageTotals, error) {
	out := domain.UsageTotals{Counts: map[string]int{}, Units: map[string]int{}}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, e := range r.events {
		if e.UserID != userID || e.CreatedAt.Before(since) {
			continue
		}
		out.Counts[e.Feature] += e.Units // units==1 per call; negative = released reservation
		out.Units[e.Feature] += e.Units
		out.EstCostMicroUSD += e.EstCostMicroUSD
	}
	return out, nil
}

func (r *MemoryUsageRepo) TotalsByFeature(_ context.Context, since time.Time) ([]domain.FeatureTotals, error) {
	by := map[string]*domain.FeatureTotals{}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, e := range r.events {
		if e.CreatedAt.Before(since) {
			continue
		}
		t, ok := by[e.Feature]
		if !ok {
			t = &domain.FeatureTotals{Feature: e.Feature}
			by[e.Feature] = t
		}
		t.Count += int64(e.Units)
		t.Units += int64(e.Units)
		t.EstCostMicroUSD += e.EstCostMicroUSD
	}
	out := make([]domain.FeatureTotals, 0, len(by))
	for _, t := range by {
		out = append(out, *t)
	}
	return out, nil
}
