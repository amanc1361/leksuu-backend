// Package usecase turns a draft request into a prompt, calls the AI provider,
// and parses the model's JSON back into a Draft. The provider is a port so the
// same code runs against a stub, a self-hosted open model, or any OpenAI-
// compatible endpoint.
package usecase

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/ai/voice"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/providererr"
)

// Provider performs a single chat-style completion. Name identifies the
// backend. maxTokens caps the billed output (<= 0 = provider default);
// the returned TokenUsage is the provider-reported consumption
// (Reported=false when the endpoint returned no usage block).
type Provider interface {
	Name() string
	Complete(ctx context.Context, system, user string, maxTokens int) (string, domain.TokenUsage, error)
}

// Output caps per feature (audit-infra #12): a runaway reply is billed in
// full, so every completion carries a ceiling. Chat replies are one or two
// short sentences plus brief correction; writing feedback is a JSON object
// with a handful of issues. Admin authoring gets more room; translation of
// a word/phrase needs almost none. Internal constants — the admin contract
// (settings) is unchanged.
const (
	maxTokensChat      = 800
	maxTokensWriting   = 1200
	maxTokensDraft     = 2000
	maxTokensVocab     = 1500
	maxTokensTranslate = 200
)

// SettingsProvider supplies the live admin-managed AI configuration. The
// settings module's service satisfies it.
type SettingsProvider interface {
	AISettings(ctx context.Context) (settingsdomain.AISettings, error)
}

// ProviderFactory builds a completion provider from admin settings. The ai
// module facade supplies it (stub / OpenAI-compatible adapters live there).
// proxyURL is the admin egress proxy for provider calls ("" = direct).
type ProviderFactory func(cfg settingsdomain.AIProviderConfig, temperature float64, proxyURL string) Provider

var (
	// ErrDisabled is returned when the admin has switched the AI coach off.
	ErrDisabled = apperr.New("ai.disabled", apperr.KindForbidden)
	// ErrQuotaExceeded is returned when a per-user cap is reached.
	ErrQuotaExceeded = apperr.New("ai.quota_exceeded", apperr.KindForbidden)
)

type Service struct {
	provider   Provider // env-configured fallback when no settings are wired
	settings   SettingsProvider
	factory    ProviderFactory
	usage      domain.UsageRepository
	pronTester PronTester
	clock      func() time.Time
	// quotaLocks serialize quota check+reserve per user (striped by user id
	// hash) so concurrent requests cannot overshoot a cap. Per-process only.
	quotaLocks [64]sync.Mutex
	// voiceActive is the one-live-voice-session-per-user registry
	// (in-process; a second process would need a shared lock).
	voiceMu     sync.Mutex
	voiceActive map[string]struct{}
	// voiceDial opens a provider session; a field so tests can substitute
	// a fake provider. Nil means voice.Dial.
	voiceDial func(ctx context.Context, cfg voice.Config, params voice.Params) (voice.Session, error)
}

func NewService(p Provider) *Service { return &Service{provider: p, clock: time.Now} }

// SetSettingsProvider wires live admin settings (read on every request).
func (s *Service) SetSettingsProvider(sp SettingsProvider) { s.settings = sp }

// SetProviderFactory wires construction of providers from admin settings.
func (s *Service) SetProviderFactory(f ProviderFactory) { s.factory = f }

// SetUsageRepository wires the usage ledger behind caps and reporting.
func (s *Service) SetUsageRepository(r domain.UsageRepository) { s.usage = r }

func (s *Service) ProviderName() string { return s.provider.Name() }

// aiConfig resolves the effective AI settings for one request: live admin
// settings when wired, otherwise defaults (env provider still applies).
func (s *Service) aiConfig(ctx context.Context) settingsdomain.AISettings {
	if s.settings != nil {
		if cfg, err := s.settings.AISettings(ctx); err == nil {
			cfg.Normalize()
			return cfg
		}
	}
	return settingsdomain.DefaultAISettings()
}

// buildProvider constructs the provider for one feature config; without a
// factory (tests, env-only wiring) the env provider serves everything.
func (s *Service) buildProvider(cfg settingsdomain.AIProviderConfig, temperature float64, proxyURL string) Provider {
	if s.factory == nil {
		return s.provider
	}
	return s.factory(cfg, temperature, proxyURL)
}

// complete runs one completion on the feature provider, retrying once on the
// configured fallback when it differs and the primary fails. Returns the raw
// output, the name of the provider that actually answered, and its reported
// token usage (zero when the answering provider reported none).
func (s *Service) complete(ctx context.Context, cfg settingsdomain.AISettings, featureName string, feature settingsdomain.AIProviderConfig, system, user string, maxTokens int) (string, string, domain.TokenUsage, error) {
	primary := s.buildProvider(feature, cfg.Temperature, cfg.ProxyURL)
	raw, usage, err := primary.Complete(ctx, system, user, maxTokens)
	if err == nil {
		return raw, primary.Name(), usage, nil
	}
	providererr.Log(ctx, featureName, feature.Provider, feature.Model, err)
	if cfg.Fallback != feature {
		fb := s.buildProvider(cfg.Fallback, cfg.Temperature, cfg.ProxyURL)
		if fb.Name() != primary.Name() {
			raw2, usage2, err2 := fb.Complete(ctx, system, user, maxTokens)
			if err2 == nil {
				return raw2, fb.Name(), usage2, nil
			}
			providererr.Log(ctx, featureName+"-fallback", cfg.Fallback.Provider, cfg.Fallback.Model, err2)
		}
	}
	return "", primary.Name(), domain.TokenUsage{}, err
}

const systemPrompt = `You are a language-learning content author. ` +
	`Produce A1-friendly content for a learner. ` +
	`Respond with STRICT JSON only — no markdown, no commentary. ` +
	`Schema: {"title":string,"story":string,"story_translation":string,` +
	`"pov_questions":[string],"exercises":[{"kind":"mcq|fill_blank|true_false","prompt":string,"options":[string],"answer":string}]}.`

const systemPromptVocab = `You are a vocabulary author. Produce CEFR-appropriate vocabulary. ` +
	`Respond with a STRICT JSON array only — no markdown, no commentary. ` +
	`Schema: [{"lemma":string,"meaning":string,"example":string}].`

const systemPromptTranslate = `You are a precise bilingual translator. ` +
	`Respond with ONLY the translation of the given word or phrase — ` +
	`no quotes, no romanization, no notes, no extra text.`

// Translate returns the meaning of a word/phrase in the target language.
func (s *Service) Translate(ctx context.Context, in domain.TranslateInput) (string, string, error) {
	if strings.TrimSpace(in.Text) == "" {
		return "", "", apperr.ErrBadRequest
	}
	if in.ToLang == "" {
		in.ToLang = "fa"
	}
	user := fmt.Sprintf("Translate the word or phrase %q from %s to %s. Respond with only the translation.",
		in.Text, in.FromLang, in.ToLang)
	cfg := s.aiConfig(ctx)
	raw, name, _, err := s.complete(ctx, cfg, "translate", cfg.Chat, systemPromptTranslate, user, maxTokensTranslate)
	if err != nil {
		return "", name, err
	}
	out := cleanTranslation(raw)
	if out == "" {
		return "", name, apperr.New("ai.bad_output", apperr.KindValidation)
	}
	return out, name, nil
}

// cleanTranslation strips fences/quotes and keeps the first non-empty line.
func cleanTranslation(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		line = strings.Trim(line, "\"'“”«»")
		if line != "" {
			return line
		}
	}
	return ""
}

func (s *Service) Draft(ctx context.Context, in domain.DraftInput) (*domain.Draft, string, error) {
	if strings.TrimSpace(in.Topic) == "" {
		return nil, "", apperr.ErrBadRequest
	}
	if in.Level == "" {
		in.Level = "A1"
	}
	if in.TargetLang == "" {
		in.TargetLang = "en"
	}
	user := fmt.Sprintf(
		"Write a short POV mini-story (3-6 simple sentences) in %q at CEFR %s about: %q. "+
			"Provide a translation of the story into %q in story_translation. "+
			"Add 2-3 point-of-view comprehension questions in pov_questions, and 2-3 exercises. "+
			"All story text must be in %q.",
		in.TargetLang, in.Level, in.Topic, in.NativeLang, in.TargetLang)

	cfg := s.aiConfig(ctx)
	raw, name, _, err := s.complete(ctx, cfg, "draft", cfg.Writing, systemPrompt, user, maxTokensDraft)
	if err != nil {
		return nil, name, err
	}
	d, err := parseDraft(raw)
	if err != nil {
		return nil, name, apperr.New("ai.bad_output", apperr.KindValidation)
	}
	return d, name, nil
}

// DraftVocab asks the model for a batch of vocabulary items in the target
// language with meanings in the native language.
func (s *Service) DraftVocab(ctx context.Context, in domain.VocabInput) ([]domain.DraftVocab, string, error) {
	if in.TargetLang == "" {
		in.TargetLang = "en"
	}
	if in.Level == "" {
		in.Level = "A1"
	}
	n := in.Count
	if n <= 0 || n > 30 {
		n = 10
	}
	user := fmt.Sprintf(
		"List %d CEFR %s vocabulary items in %q about %q. "+
			"For each item give: lemma in %q, meaning in %q, and one short example sentence in %q. "+
			"Keep it simple and useful for a beginner.",
		n, in.Level, in.TargetLang, in.Topic, in.TargetLang, in.NativeLang, in.TargetLang)

	cfg := s.aiConfig(ctx)
	raw, name, _, err := s.complete(ctx, cfg, "vocab", cfg.Writing, systemPromptVocab, user, maxTokensVocab)
	if err != nil {
		return nil, name, err
	}
	items, err := parseVocabArray(raw)
	if err != nil {
		return nil, name, apperr.New("ai.bad_output", apperr.KindValidation)
	}
	return items, name, nil
}

func parseVocabArray(raw string) ([]domain.DraftVocab, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	if i := strings.IndexByte(s, '['); i >= 0 {
		if j := strings.LastIndexByte(s, ']'); j >= i {
			s = s[i : j+1]
		}
	}
	var items []domain.DraftVocab
	if err := json.Unmarshal([]byte(s), &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("empty vocab")
	}
	return items, nil
}

// parseDraft extracts the JSON object from the model output (tolerating code
// fences or surrounding prose) and unmarshals it.
func parseDraft(raw string) (*domain.Draft, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	if i := strings.IndexByte(s, '{'); i >= 0 {
		if j := strings.LastIndexByte(s, '}'); j >= i {
			s = s[i : j+1]
		}
	}
	var d domain.Draft
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		return nil, err
	}
	if strings.TrimSpace(d.Story) == "" {
		return nil, fmt.Errorf("empty story")
	}
	return &d, nil
}

// --- Learner-facing AI (Phase 3) ---

// systemPromptWriting builds the writing-coach prompt. Explanations follow
// the admin setting: target language only (default) or the native language.
func systemPromptWriting(explanationLang string) string {
	where := "Write \"summary\" and every \"explanation\" ONLY in the target language, " +
		"in simple words suited to the learner's level. Never use the learner's native language."
	if explanationLang == "native" {
		where = "Write \"summary\" and every \"explanation\" in the learner's native language."
	}
	return `You are a friendly writing coach for a language learner. ` +
		`Assess and correct the learner's writing. ` +
		`Respond with STRICT JSON only — no markdown, no commentary. ` +
		`Schema: {"corrected":string,"cefr":string,"score":number,"summary":string,` +
		`"issues":[{"original":string,"suggestion":string,"explanation":string}]}. ` +
		`"score" is an integer 0-100. "cefr" is one of A1,A2,B1,B2,C1,C2. ` +
		where + ` Stay faithful to what the learner meant; do not invent new content.`
}

// WritingFeedback corrects a learner's text and estimates its CEFR level.
// Returns the feedback, the name of the provider that answered, and its
// reported token usage. Usage is returned even when parsing the feedback
// fails: the provider billed those tokens either way.
func (s *Service) WritingFeedback(ctx context.Context, in domain.WritingInput) (*domain.WritingFeedback, string, domain.TokenUsage, error) {
	if strings.TrimSpace(in.Text) == "" {
		return nil, "", domain.TokenUsage{}, apperr.ErrBadRequest
	}
	cfg := s.aiConfig(ctx)
	if !cfg.Enabled {
		return nil, "", domain.TokenUsage{}, ErrDisabled
	}
	if in.TargetLang == "" {
		in.TargetLang = "en"
	}
	if in.NativeLang == "" {
		in.NativeLang = "fa"
	}
	if in.Level == "" {
		in.Level = "A1"
	}
	user := fmt.Sprintf(
		"The learner studies %q at CEFR %s; their native language is %q. "+
			"Correct and assess this text:\n%q",
		in.TargetLang, in.Level, in.NativeLang, in.Text)
	raw, name, usage, err := s.complete(ctx, cfg, domain.FeatureWriting, cfg.Writing, systemPromptWriting(cfg.ExplanationLang), user, maxTokensWriting)
	if err != nil {
		return nil, name, usage, err
	}
	fb, err := parseWriting(raw)
	if err != nil {
		return nil, name, usage, apperr.New("ai.bad_output", apperr.KindValidation)
	}
	return fb, name, usage, nil
}

// The conversation is ONLY in the target language: no translation, no
// native-language words, ever. Corrections are brief and in the target
// language too.
const systemPromptChat = `You are a patient, friendly conversation tutor for a language learner. ` +
	`Always reply ONLY in the TARGET language using simple words and short sentences ` +
	`suited to the learner's CEFR level, and ask one short follow-up question. ` +
	`Never use the learner's native language and never translate. ` +
	`If the learner made a mistake, first give a very brief correction in the target ` +
	`language (for example: Say: "I go to school."), then continue the conversation. ` +
	`Respond with STRICT JSON only — no markdown, no commentary. ` +
	`Schema: {"reply":string}.`

// Chat continues a level-limited, target-language-only conversation as a
// tutor. Returns the reply, the name of the provider that answered, and its
// reported token usage (also on parse failure — those tokens were billed).
func (s *Service) Chat(ctx context.Context, in domain.ChatInput) (*domain.ChatReply, string, domain.TokenUsage, error) {
	sc := cleanScenario(in.Scenario)
	if len(in.Messages) == 0 && sc == nil {
		return nil, "", domain.TokenUsage{}, apperr.ErrBadRequest
	}
	cfg := s.aiConfig(ctx)
	if !cfg.Enabled {
		return nil, "", domain.TokenUsage{}, ErrDisabled
	}
	if len(in.Messages) > cfg.MaxHistoryTurns {
		in.Messages = in.Messages[len(in.Messages)-cfg.MaxHistoryTurns:]
	}
	if in.TargetLang == "" {
		in.TargetLang = "en"
	}
	if in.NativeLang == "" {
		in.NativeLang = "fa"
	}
	if in.Level == "" {
		in.Level = "A1"
	}
	var b strings.Builder
	for _, m := range in.Messages {
		role := "Learner"
		if m.Role == "assistant" {
			role = "Tutor"
		}
		fmt.Fprintf(&b, "%s: %s\n", role, strings.TrimSpace(m.Content))
	}
	user := fmt.Sprintf(
		"Target language: %s. Native language: %s. CEFR level: %s.\n"+
			"Continue as the Tutor. Conversation so far:\n%s",
		in.TargetLang, in.NativeLang, in.Level, b.String())
	if sc != nil {
		role := sc.AIRole
		if role == "" {
			role = "a friendly colleague"
		}
		user = fmt.Sprintf(
			"Target language: %s. Native language: %s. CEFR level: %s.\n"+
				"ROLEPLAY. Situation: %s. You play %s; the learner plays %s. "+
				"The learner's goal: %s. Stay in character, keep every turn to one or two short sentences, "+
				"and steer the conversation so the learner gets to practise that goal. "+
				"If the learner makes a mistake, model the correct form naturally in your reply.\n",
			in.TargetLang, in.NativeLang, in.Level, sc.Title, role, orDefault(sc.LearnerRole, "themself"), orDefault(sc.Goal, sc.Title))
		if len(in.Messages) == 0 {
			user += "Open the conversation with your first line."
		} else {
			user += "Conversation so far:\n" + b.String()
		}
	}
	raw, name, usage, err := s.complete(ctx, cfg, domain.FeatureChat, cfg.Chat, systemPromptChat, user, maxTokensChat)
	if err != nil {
		return nil, name, usage, err
	}
	rep, err := parseChat(raw)
	if err != nil {
		return nil, name, usage, apperr.New("ai.bad_output", apperr.KindValidation)
	}
	rep.Translation = "" // target-language only: never surface a translation
	return rep, name, usage, nil
}

// cleanScenario trims a roleplay scenario and caps its fields (they come from
// lesson content, but still reach the model verbatim). Nil when it is empty.
func cleanScenario(sc *domain.ChatScenario) *domain.ChatScenario {
	if sc == nil {
		return nil
	}
	clip := func(s string) string {
		s = strings.TrimSpace(s)
		if r := []rune(s); len(r) > 200 {
			s = string(r[:200])
		}
		return s
	}
	out := &domain.ChatScenario{Title: clip(sc.Title), Goal: clip(sc.Goal), AIRole: clip(sc.AIRole), LearnerRole: clip(sc.LearnerRole)}
	if out.Title == "" && out.Goal == "" {
		return nil
	}
	if out.Title == "" {
		out.Title = out.Goal
	}
	return out
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// extractJSONObject pulls the outermost {...} from model output, tolerating
// code fences or surrounding prose.
func extractJSONObject(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	if i := strings.IndexByte(s, '{'); i >= 0 {
		if j := strings.LastIndexByte(s, '}'); j >= i {
			s = s[i : j+1]
		}
	}
	return s
}

func parseWriting(raw string) (*domain.WritingFeedback, error) {
	var fb domain.WritingFeedback
	if err := json.Unmarshal([]byte(extractJSONObject(raw)), &fb); err != nil {
		return nil, err
	}
	if strings.TrimSpace(fb.Corrected) == "" {
		return nil, fmt.Errorf("empty corrected")
	}
	if fb.CEFR == "" {
		fb.CEFR = "A1"
	}
	if fb.Score < 0 {
		fb.Score = 0
	}
	if fb.Score > 100 {
		fb.Score = 100
	}
	return &fb, nil
}

func parseChat(raw string) (*domain.ChatReply, error) {
	var rep domain.ChatReply
	if err := json.Unmarshal([]byte(extractJSONObject(raw)), &rep); err != nil {
		return nil, err
	}
	if strings.TrimSpace(rep.Reply) == "" {
		return nil, fmt.Errorf("empty reply")
	}
	return &rep, nil
}
