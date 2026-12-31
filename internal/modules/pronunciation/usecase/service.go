// Package usecase scores a recording via a swappable Scorer port. The same code
// runs against a deterministic stub (dev / before a GPU) or an HTTP scoring
// service (Whisper + GOP/wav2vec2) once one is available.
package usecase

import (
	"context"
	"strings"

	aidomain "github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
)

// SettingsProvider supplies the live admin-managed AI configuration.
type SettingsProvider interface {
	AISettings(ctx context.Context) (settingsdomain.AISettings, error)
}

// ScorerFactory builds a scorer from admin settings
// (stub / azure / http / gemini / openai).
type ScorerFactory func(cfg settingsdomain.AISettings) Scorer

// Scorer assesses pronunciation. Name identifies the backend. The returned
// TokenUsage is the provider-reported consumption for the usage ledger
// (zero/Reported=false for stub/azure/http scorers and whenever the LLM
// endpoint returns no usage block).
type Scorer interface {
	Name() string
	Score(ctx context.Context, in domain.ScoreInput) (*domain.Assessment, aidomain.TokenUsage, error)
}

// Rewarder grants XP (the gamification service satisfies it structurally).
type Rewarder interface {
	Award(ctx context.Context, userID string, xp int, reason string) error
}

// GoodScore is the threshold at which a line counts as well-pronounced.
const GoodScore = 85

const goodReward = 3

var ErrScoringUnavailable = apperr.New("pronunciation.unavailable", apperr.KindConflict)

type Service struct {
	scorer   Scorer // env-configured fallback when no settings are wired
	repo     domain.Repository
	rewarder Rewarder
	settings SettingsProvider
	factory  ScorerFactory
}

func NewService(s Scorer, repo domain.Repository, rewarder Rewarder) *Service {
	return &Service{scorer: s, repo: repo, rewarder: rewarder}
}

// SetSettingsProvider wires live admin settings (read on every request).
func (s *Service) SetSettingsProvider(sp SettingsProvider) { s.settings = sp }

// SetScorerFactory wires construction of scorers from admin settings.
func (s *Service) SetScorerFactory(f ScorerFactory) { s.factory = f }

// resolveScorer picks the scorer for one request: admin settings when
// wired, otherwise the env-configured scorer.
func (s *Service) resolveScorer(ctx context.Context) Scorer {
	if s.settings != nil && s.factory != nil {
		if cfg, err := s.settings.AISettings(ctx); err == nil {
			cfg.Normalize()
			return s.factory(cfg)
		}
	}
	return s.scorer
}

func (s *Service) ProviderName(ctx context.Context) string {
	sc := s.resolveScorer(ctx)
	if sc == nil {
		return ""
	}
	return sc.Name()
}

// scorerAvailable reports whether a scorer can actually run: not the stub,
// and — for scorers that know their own configuration state (e.g. an LLM
// scorer without an API key) — configured.
func scorerAvailable(sc Scorer) bool {
	if sc == nil || sc.Name() == "stub" || sc.Name() == "" {
		return false
	}
	if a, ok := sc.(interface{ Available() bool }); ok {
		return a.Available()
	}
	return true
}

func (s *Service) Available(ctx context.Context) bool {
	return scorerAvailable(s.resolveScorer(ctx))
}

// Score assesses a recording and (when an item is given) persists the result,
// keeping the best score per line and awarding XP the first time a line is
// pronounced well. Persistence is best-effort: a storage error never blocks
// returning the assessment to the learner. Token usage is returned even on
// provider-output errors (those tokens were billed); oversized audio is
// rejected before the scorer runs.
func (s *Service) Score(ctx context.Context, userID, itemID string, line int, in domain.ScoreInput) (*domain.Assessment, *domain.LineScore, aidomain.TokenUsage, error) {
	if strings.TrimSpace(in.Expected) == "" || len(in.Audio) == 0 {
		return nil, nil, aidomain.TokenUsage{}, apperr.ErrBadRequest
	}
	if err := CheckAudioCap(in.Audio); err != nil {
		return nil, nil, aidomain.TokenUsage{}, err
	}
	// A text-derived demo value is never a measurement of the user's voice.
	// Preserve existing history, but do not add fake scores or grant rewards.
	scorer := s.resolveScorer(ctx)
	if !scorerAvailable(scorer) {
		return nil, nil, aidomain.TokenUsage{}, ErrScoringUnavailable
	}
	if in.Lang == "" {
		in.Lang = "en"
	}
	a, usage, err := scorer.Score(ctx, in)
	if err != nil {
		return nil, nil, usage, err
	}
	if a == nil || a.Overall < 0 || a.Overall > 100 || len(a.Words) > 1000 || len(a.Feedback) > 24 {
		return nil, nil, usage, apperr.New("pronunciation.bad_output", apperr.KindValidation)
	}
	for _, word := range a.Words {
		if word.Score < 0 || word.Score > 100 {
			return nil, nil, usage, apperr.New("pronunciation.bad_output", apperr.KindValidation)
		}
	}
	for _, value := range []*int{a.Accuracy, a.Fluency, a.Prosody, a.Rhythm, a.Pauses} {
		if value != nil && (*value < 0 || *value > 100) {
			return nil, nil, usage, apperr.New("pronunciation.bad_output", apperr.KindValidation)
		}
	}
	for _, feedback := range a.Feedback {
		if len(feedback.Message) > 2000 || len(feedback.Word) > 200 || len(feedback.Dimension) > 80 {
			return nil, nil, usage, apperr.New("pronunciation.bad_output", apperr.KindValidation)
		}
	}
	if s.repo == nil || itemID == "" {
		return a, nil, usage, nil
	}
	ls, prevBest, err := s.repo.Upsert(ctx, userID, itemID, line, a.Overall)
	if err != nil {
		return a, nil, usage, nil
	}
	if s.rewarder != nil && prevBest < GoodScore && a.Overall >= GoodScore {
		_ = s.rewarder.Award(ctx, userID, goodReward, "pronunciation")
	}
	return a, &ls, usage, nil
}

// Scores returns the user's persisted line scores for an item.
func (s *Service) Scores(ctx context.Context, userID, itemID string) ([]domain.LineScore, error) {
	if s.repo == nil {
		return nil, nil
	}
	return s.repo.ByItem(ctx, userID, itemID)
}

// Summary aggregates the user's pronunciation across all items.
func (s *Service) Summary(ctx context.Context, userID string) (domain.Summary, error) {
	if s.repo == nil {
		return domain.Summary{}, nil
	}
	return s.repo.Summary(ctx, userID, GoodScore)
}
