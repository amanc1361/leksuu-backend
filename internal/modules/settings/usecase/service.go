// Package usecase exposes admin settings reads/writes and a pricing view that
// the billing module consumes live (so price changes take effect immediately).
package usecase

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/shared/aiproxy"
)

// settingsTTL bounds how long a settings read is reused in-process. The
// settings row (the whole AI config included) is read on every AI and
// billing request; a few seconds of caching removes that query from the hot
// path. Writes through Update/UpsertPlan/DeletePlan refresh or invalidate
// the cache at once, so admin changes still apply immediately in this
// process; the TTL only covers changes made outside it.
const settingsTTL = 3 * time.Second

type Service struct {
	repo  domain.Repository
	plans domain.PlanRepository

	mu       sync.Mutex
	cached   *domain.Settings
	cachedAt time.Time
	plansAll []domain.Plan
	plansAt  time.Time
	// gen increments on every write; a read that started before a write
	// must not overwrite the fresher cache entry when it finishes.
	gen int
	now func() time.Time
}

func NewService(repo domain.Repository) *Service {
	return &Service{repo: repo, now: time.Now}
}

// invalidateLocked drops both cache entries. Caller holds s.mu.
func (s *Service) invalidateLocked() {
	s.cached = nil
	s.plansAll = nil
	s.gen++
}

// SetPlans wires the dynamic subscription-plan repository (optional; when unset,
// Pricing falls back to the fixed config-based plans).
func (s *Service) SetPlans(p domain.PlanRepository) { s.plans = p }

// PlansAll returns every plan (admin management).
func (s *Service) PlansAll(ctx context.Context) ([]domain.Plan, error) {
	if s.plans == nil {
		return nil, nil
	}
	return s.plansCached(ctx)
}

// plansCached returns the plan list, reusing a copy younger than settingsTTL.
// The returned slice is a copy; callers may not mutate the cache through it.
func (s *Service) plansCached(ctx context.Context) ([]domain.Plan, error) {
	s.mu.Lock()
	if s.plansAll != nil && s.now().Sub(s.plansAt) < settingsTTL {
		out := append([]domain.Plan(nil), s.plansAll...)
		s.mu.Unlock()
		return out, nil
	}
	gen := s.gen
	s.mu.Unlock()

	plans, err := s.plans.List(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.gen == gen {
		s.plansAll = append([]domain.Plan(nil), plans...)
		s.plansAt = s.now()
	}
	s.mu.Unlock()
	return plans, nil
}

// UpsertPlan creates or updates a plan after validation.
func (s *Service) UpsertPlan(ctx context.Context, p domain.Plan) error {
	if s.plans == nil {
		return nil
	}
	if p.Product != domain.ProductCourses && p.Product != domain.ProductClasses {
		return domain.ErrInvalidProduct
	}
	p.ID = strings.TrimSpace(p.ID)
	p.Title = strings.TrimSpace(p.Title)
	if p.ID == "" || p.Title == "" || p.AmountToman < 0 || p.Days <= 0 {
		return domain.ErrInvalidPlan
	}
	if err := s.plans.Upsert(ctx, p); err != nil {
		return err
	}
	s.mu.Lock()
	s.invalidateLocked()
	s.mu.Unlock()
	return nil
}

// DeletePlan removes a plan by (product, id).
func (s *Service) DeletePlan(ctx context.Context, product, id string) error {
	if s.plans == nil {
		return nil
	}
	if err := s.plans.Delete(ctx, product, id); err != nil {
		return err
	}
	s.mu.Lock()
	s.invalidateLocked()
	s.mu.Unlock()
	return nil
}

// Get returns the current settings (defaults if unset), reusing an
// in-process copy younger than settingsTTL. Every call returns a fresh
// copy, so callers masking secrets or normalizing cannot poison the cache.
func (s *Service) Get(ctx context.Context) (*domain.Settings, error) {
	s.mu.Lock()
	if s.cached != nil && s.now().Sub(s.cachedAt) < settingsTTL {
		cp := *s.cached
		s.mu.Unlock()
		return &cp, nil
	}
	gen := s.gen
	s.mu.Unlock()

	cfg, err := s.repo.Get(ctx)
	if err != nil {
		return nil, err
	}
	if cfg != nil {
		s.mu.Lock()
		if s.gen == gen {
			cp := *cfg
			s.cached = &cp
			s.cachedAt = s.now()
		}
		s.mu.Unlock()
	}
	return cfg, nil
}

// Update validates and persists the settings. Stored AI secrets survive a
// save that sends them back empty or masked, and a payload with no AI block
// at all (older client) keeps the stored AI configuration.
func (s *Service) Update(ctx context.Context, in domain.Settings) (*domain.Settings, error) {
	// Bypass the cache here: merging stored secrets must see the persisted
	// record, not a copy that may predate an external change.
	if existing, err := s.repo.Get(ctx); err == nil && existing != nil {
		if in.AI.IsZero() {
			in.AI = existing.AI
		} else {
			in.AI.MergeSecrets(existing.AI)
		}
	}
	in.Normalize()
	if err := aiproxy.Validate(in.AI.ProxyURL); err != nil {
		return nil, domain.ErrInvalidProxy
	}
	if err := s.repo.Save(ctx, &in); err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.invalidateLocked()
	cp := in
	s.cached = &cp
	s.cachedAt = s.now()
	s.mu.Unlock()
	return &in, nil
}

// AISettings returns the live AI-coach configuration (with real secrets;
// only admin-facing responses are masked). The ai and pronunciation modules
// read this on every request (served from the settingsTTL cache, refreshed
// at once by Update) so admin changes apply without a redeploy.
func (s *Service) AISettings(ctx context.Context) (domain.AISettings, error) {
	cfg, err := s.Get(ctx)
	if err != nil {
		return domain.DefaultAISettings(), err
	}
	ai := cfg.AI
	ai.Normalize()
	return ai, nil
}

// --- billing.SettingsProvider implementation ---

// PlanOptionView mirrors billing.domain.PlanOption without importing it (avoids
// a dependency cycle); billing maps these into its own type.
type PlanOptionView struct {
	ID          string
	Title       string
	AmountToman int
	Days        int
}

// Pricing is the subset of settings billing needs, resolved live.
type Pricing struct {
	FreeDailyLimit int
	GemUnlockCost  int
	CoursePlans    []PlanOptionView
	ClassPlans     []PlanOptionView
}

// Pricing returns the live course-subscription pricing for billing. Plans come
// from the dynamic plan repository when available; otherwise it falls back to
// the fixed config-based monthly/yearly plans.
func (s *Service) Pricing(ctx context.Context) (Pricing, error) {
	cfg, err := s.Get(ctx)
	if err != nil {
		return Pricing{}, err
	}
	p := Pricing{FreeDailyLimit: cfg.FreeDailyLimit, GemUnlockCost: cfg.GemUnlockCost}
	if s.plans != nil {
		all, _ := s.plansCached(ctx)
		var course, class []domain.Plan
		for _, pl := range all {
			if !pl.Active {
				continue
			}
			switch pl.Product {
			case domain.ProductCourses:
				course = append(course, pl)
			case domain.ProductClasses:
				class = append(class, pl)
			}
		}
		if len(course) > 0 || len(class) > 0 {
			p.CoursePlans = toViews(course)
			p.ClassPlans = toViews(class)
			return p, nil
		}
	}
	// Fallback: the previously hardcoded plans from the settings record.
	p.CoursePlans = []PlanOptionView{
		{ID: "monthly", Title: "ماهانه", AmountToman: cfg.CourseMonthlyToman, Days: cfg.CourseMonthlyDays},
		{ID: "yearly", Title: "سالانه", AmountToman: cfg.CourseYearlyToman, Days: cfg.CourseYearlyDays},
	}
	p.ClassPlans = []PlanOptionView{
		{ID: "monthly", Title: "ماهانه", AmountToman: cfg.ClassMonthlyToman, Days: cfg.ClassMonthlyDays},
		{ID: "yearly", Title: "سالانه", AmountToman: cfg.ClassYearlyToman, Days: cfg.ClassYearlyDays},
	}
	return p, nil
}

func toViews(plans []domain.Plan) []PlanOptionView {
	out := make([]PlanOptionView, 0, len(plans))
	for _, pl := range plans {
		out = append(out, PlanOptionView{ID: pl.ID, Title: pl.Title, AmountToman: pl.AmountToman, Days: pl.Days})
	}
	return out
}

// RoomJoinWindowMin exposes the live class-room join window (for the tutor/classroom modules).
func (s *Service) RoomJoinWindowMin(ctx context.Context) int {
	cfg, err := s.Get(ctx)
	if err != nil {
		return domain.Defaults().RoomJoinWindowMin
	}
	return cfg.RoomJoinWindowMin
}

// TutorPayoutPerHourToman returns the per-hour tutor payout rate (Toman).
func (s *Service) TutorPayoutPerHourToman(ctx context.Context) int {
	cur, err := s.Get(ctx)
	if err != nil {
		return domain.Defaults().TutorPayoutPerHourToman
	}
	return cur.TutorPayoutPerHourToman
}

// TeacherSharePercent returns the teacher's share of a session price (0–100).
func (s *Service) TeacherSharePercent(ctx context.Context) int {
	cur, err := s.Get(ctx)
	if err != nil {
		return domain.Defaults().TeacherSharePercent
	}
	return cur.TeacherSharePercent
}
