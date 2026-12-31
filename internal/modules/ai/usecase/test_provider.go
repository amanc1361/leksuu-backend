package usecase

import (
	"context"
	"strings"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/ai/voice"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/providererr"
)

// PronTester probes the configured pronunciation scorer (pronunciation
// service satisfies it). Wired by the app; nil when unavailable.
type PronTester interface {
	ProbePronunciation(ctx context.Context) (provider, model string, err error)
}

// SetPronTester wires the pronunciation probe for the admin test endpoint.
func (s *Service) SetPronTester(t PronTester) { s.pronTester = t }

// TestResult is the admin provider-probe outcome.
type TestResult struct {
	OK        bool   `json:"ok"`
	Feature   string `json:"feature"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// TestProvider sends a minimal probe to the provider configured for one
// feature ("chat" | "writing" | "pron" | "voice") so an admin can verify
// key/model/connection from the panel. Provider failures are reported in
// the result (with HTTP status + response snippet), not as Go errors.
func (s *Service) TestProvider(ctx context.Context, feature string) (TestResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cfg := s.aiConfig(ctx)
	start := time.Now()
	res := TestResult{Feature: feature}
	finish := func(err error) TestResult {
		res.LatencyMS = time.Since(start).Milliseconds()
		if err != nil {
			res.Error = err.Error()
			return res
		}
		res.OK = true
		return res
	}

	switch feature {
	case domain.FeatureChat, domain.FeatureWriting:
		pcfg := cfg.Chat
		if feature == domain.FeatureWriting {
			pcfg = cfg.Writing
		}
		res.Provider, res.Model = pcfg.Provider, pcfg.Model
		if pcfg.Provider == "stub" || pcfg.Provider == "" {
			res.Provider = "stub"
			return finish(errStubConfigured(feature)), nil
		}
		p := s.buildProvider(pcfg, 0, cfg.ProxyURL)
		if i := strings.Index(p.Name(), ":"); i >= 0 && res.Model == "" {
			res.Model = p.Name()[i+1:]
		}
		_, _, err := p.Complete(ctx, "You are a connection test. Reply with exactly: OK", "Reply with OK", 64)
		if err != nil {
			providererr.Log(ctx, feature+"-test", pcfg.Provider, pcfg.Model, err)
		}
		return finish(err), nil
	case domain.FeaturePron:
		res.Provider = cfg.Pron.Provider
		res.Model = cfg.Pron.Model
		if cfg.Pron.Provider == "stub" || cfg.Pron.Provider == "" {
			res.Provider = "stub"
			return finish(errStubConfigured(feature)), nil
		}
		if s.pronTester == nil {
			return finish(apperr.New("pronunciation.unavailable", apperr.KindConflict)), nil
		}
		provider, model, err := s.pronTester.ProbePronunciation(ctx)
		if provider != "" {
			res.Provider = provider
		}
		if model != "" {
			res.Model = model
		}
		return finish(err), nil
	case domain.FeatureVoice:
		// Probe the live-voice provider: dial and complete the session
		// handshake (no greeting, no audio), then hang up. Works while
		// voice is still disabled, so an admin can verify key/model/proxy
		// before switching it on.
		res.Provider = cfg.Voice.Provider
		res.Model = cfg.VoiceModel()
		vcfg, err := resolveVoiceConfig(cfg)
		if err != nil {
			return finish(errVoiceKeyMissing(cfg.Voice.Provider)), nil
		}
		dial := s.voiceDial
		if dial == nil {
			dial = voice.Dial
		}
		sess, err := dial(ctx, vcfg, voice.Params{Lang: "en", Level: "A1"})
		if err != nil {
			providererr.Log(ctx, "voice-test", vcfg.Provider, vcfg.Model, err)
			return finish(err), nil
		}
		_ = sess.Close()
		return finish(nil), nil
	default:
		return TestResult{}, apperr.ErrBadRequest
	}
}

type stubError struct{ feature string }

func (e *stubError) Error() string {
	return "stub provider configured for " + e.feature + ": no real model is connected; choose a provider and enter its API key in AI settings"
}

func errStubConfigured(feature string) error {
	return &stubError{feature}
}

type voiceKeyError struct{ provider string }

func (e *voiceKeyError) Error() string {
	return "no API key for voice provider " + e.provider + ": set voice.api_key in AI settings, or configure the chat provider with a " + e.provider + " key so it can be reused"
}

func errVoiceKeyMissing(provider string) error { return &voiceKeyError{provider: provider} }
