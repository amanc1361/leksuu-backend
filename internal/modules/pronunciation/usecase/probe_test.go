package usecase

import (
	"bytes"
	"context"
	"testing"

	aidomain "github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
)

type probeScorer struct{ gotAudio []byte }

func (probeScorer) Name() string { return "openai:gpt-audio-1.5" }
func (p *probeScorer) Score(_ context.Context, in domain.ScoreInput) (*domain.Assessment, aidomain.TokenUsage, error) {
	p.gotAudio = in.Audio
	return &domain.Assessment{Overall: 0, Words: []domain.WordScore{{Word: "hello", Score: 0}}}, aidomain.TokenUsage{}, nil
}

func TestProbePronunciationSilentWAV(t *testing.T) {
	scorer := &probeScorer{}
	svc := NewService(scorer, nil, nil)
	provider, model, err := svc.ProbePronunciation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if provider != "openai" || model != "gpt-audio-1.5" {
		t.Fatalf("provider/model = %q/%q", provider, model)
	}
	if !bytes.HasPrefix(scorer.gotAudio, []byte("RIFF")) || len(scorer.gotAudio) != 44+16000 {
		t.Fatalf("probe audio is not 0.5s WAV: %d bytes", len(scorer.gotAudio))
	}
}

func TestProbePronunciationStubUnavailable(t *testing.T) {
	svc := NewService(stubLike{}, nil, nil)
	provider, _, err := svc.ProbePronunciation(context.Background())
	if err == nil || provider != "stub" {
		t.Fatalf("provider=%q err=%v", provider, err)
	}
}

type stubLike struct{}

func (stubLike) Name() string { return "stub" }
func (stubLike) Score(context.Context, domain.ScoreInput) (*domain.Assessment, aidomain.TokenUsage, error) {
	return &domain.Assessment{}, aidomain.TokenUsage{}, nil
}
