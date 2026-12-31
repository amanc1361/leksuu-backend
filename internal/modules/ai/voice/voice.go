// Package voice is the live-voice provider layer: one Session interface
// over OpenAI Realtime and Gemini Live (BidiGenerateContent), normalized to
// the relay protocol — client mic audio in as PCM16 mono 16 kHz, model audio
// out as PCM16 mono 24 kHz, cumulative transcripts, coarse speaking state.
//
// Provider keys live only in Config (server-side settings) and in the
// outbound handshake; they are never returned to clients or logged. The
// outbound socket goes through the admin egress proxy (shared/aiproxy), the
// same route as every other AI provider call.
package voice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/shared/aiproxy"
	"github.com/leksuu/platform/internal/shared/ws"
)

// Provider endpoints (overridable in Config for tests / staging).
const (
	DefaultOpenAIEndpoint = "wss://api.openai.com/v1/realtime"
	DefaultGeminiEndpoint = "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"
)

// Config is everything a provider session needs, resolved from admin
// settings by the caller.
type Config struct {
	Provider string // "openai" | "gemini"
	Model    string
	APIKey   string
	ProxyURL string // egress proxy, "" = direct
	// Endpoint overrides the provider WebSocket URL (tests/staging).
	Endpoint string
}

// Params are the per-session learner choices from the relay request.
type Params struct {
	Lang  string // en | de | fr | tr
	Level string // A1..C2, "" = unspecified
	Topic string // short optional topic, already sanitized
	// Greet asks the tutor to open the conversation. The admin connection
	// test leaves it off so probing costs no generated audio.
	Greet bool
}

// EventKind classifies Session events.
type EventKind int

const (
	EventAudio      EventKind = iota + 1 // model audio chunk (PCM16 24 kHz)
	EventTranscript                      // cumulative transcript update
	EventState                           // listening | speaking | thinking
	EventEnd                             // provider ended the session gracefully
	EventError                           // provider failure; session is dead
)

// Event is one normalized provider occurrence.
type Event struct {
	Kind  EventKind
	Audio []byte // EventAudio
	Role  string // EventTranscript: "user" | "assistant"
	Text  string // EventTranscript: cumulative text for the current turn
	Final bool   // EventTranscript: turn transcript complete
	State string // EventState
	Err   error  // EventError
}

// Session is one live provider conversation. SendAudio takes PCM16 mono
// 16 kHz mic chunks; Events delivers normalized provider events until the
// session ends (channel closed after a terminal EventEnd/EventError, or
// after Close). Usage accumulates provider-reported tokens when available.
type Session interface {
	SendAudio(pcm16k []byte) error
	Events() <-chan Event
	Usage() domain.TokenUsage
	Close() error
}

// ErrProvider marks a provider-side failure (dial, handshake, error frame,
// unexpected close). The relay maps it to ai.provider_error; the wrapped
// detail is for server logs / the admin test, never the learner.
var ErrProvider = errors.New("voice provider error")

func providerError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrProvider, fmt.Sprintf(format, args...))
}

// Dial opens a provider session and waits until it is ready to take audio
// (OpenAI session.updated / Gemini setupComplete), so a returned Session is
// live and a failure here consumed nothing billable beyond the handshake.
func Dial(ctx context.Context, cfg Config, params Params) (Session, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, providerError("no API key configured for voice provider %q", cfg.Provider)
	}
	dialer, err := aiproxy.Dialer(cfg.ProxyURL)
	if err != nil {
		return nil, providerError("%v", err)
	}
	switch cfg.Provider {
	case "openai":
		return dialOpenAI(ctx, cfg, params, dialer)
	case "gemini":
		return dialGemini(ctx, cfg, params, dialer)
	default:
		return nil, providerError("unknown voice provider %q", cfg.Provider)
	}
}

// session is the shared plumbing under both adapters: the socket, the event
// channel, keepalive pings, and token accounting.
type session struct {
	conn      *ws.Conn
	events    chan Event
	done      chan struct{}
	closeOnce sync.Once

	usageMu  chan struct{} // 1-buffered mutex for usage
	usage    domain.TokenUsage
	reported bool
}

func newSession(conn *ws.Conn) *session {
	conn.SetReadTimeout(0) // provider may think silently; relay timers govern
	conn.SetWriteTimeout(10 * time.Second)
	conn.SetMaxMessageBytes(4 << 20) // base64 audio deltas
	return &session{
		conn:    conn,
		events:  make(chan Event, 64),
		done:    make(chan struct{}),
		usageMu: make(chan struct{}, 1),
	}
}

func (s *session) Events() <-chan Event { return s.events }

func (s *session) Close() error {
	s.closeOnce.Do(func() { close(s.done) })
	_ = s.conn.WriteClose(ws.CloseNormal, "")
	return s.conn.Close()
}

// emit queues an event without ever blocking the read pump for long: audio
// for a client that stopped reading is worthless, but a stuck pump would
// also stall error/close detection. Terminal events always get through.
func (s *session) emit(ev Event) {
	if ev.Kind == EventError || ev.Kind == EventEnd {
		select {
		case s.events <- ev:
		case <-s.done:
		}
		return
	}
	select {
	case s.events <- ev:
	case <-s.done:
	case <-time.After(5 * time.Second):
		// Relay is not draining (dead client); drop rather than wedge.
	}
}

func (s *session) addUsage(prompt, completion, total int) {
	if prompt <= 0 && completion <= 0 && total <= 0 {
		return
	}
	s.usageMu <- struct{}{}
	s.usage.PromptTokens += prompt
	s.usage.CompletionTokens += completion
	s.usage.TotalTokens += total
	s.reported = true
	<-s.usageMu
}

// setUsageMax records cumulative usage counters (Gemini reports session
// totals, not per-turn deltas, so adding would double-count).
func (s *session) setUsageMax(prompt, completion, total int) {
	if prompt <= 0 && completion <= 0 && total <= 0 {
		return
	}
	s.usageMu <- struct{}{}
	if prompt > s.usage.PromptTokens {
		s.usage.PromptTokens = prompt
	}
	if completion > s.usage.CompletionTokens {
		s.usage.CompletionTokens = completion
	}
	if total > s.usage.TotalTokens {
		s.usage.TotalTokens = total
	}
	s.reported = true
	<-s.usageMu
}

func (s *session) Usage() domain.TokenUsage {
	s.usageMu <- struct{}{}
	u := s.usage
	u.Reported = s.reported
	<-s.usageMu
	u.Normalize()
	return u
}

// keepalive pings the provider so proxies/NATs do not drop an idle socket
// mid-session.
func (s *session) keepalive() {
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-ticker.C:
			if err := s.conn.WritePing(); err != nil {
				return
			}
		}
	}
}

// languageName names the target language for the system instruction.
// Turkish is Istanbul Turkish, per the platform's course definition.
func languageName(lang string) string {
	switch lang {
	case "de":
		return "German"
	case "fr":
		return "French"
	case "tr":
		return "Istanbul Turkish"
	default:
		return "English"
	}
}

// systemInstruction is the tutor persona shared by both providers: target
// language only, level-appropriate, short turns, gentle in-language
// correction. The learner's native language is never used.
func systemInstruction(p Params) string {
	level := p.Level
	if level == "" {
		level = "A2"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You are a patient, friendly conversation tutor for a language learner. "+
		"Speak ONLY in %s. Never use any other language, never translate, and never explain grammar in another language. "+
		"The learner is at CEFR level %s: use simple words and short sentences suited to that level, speak slowly and clearly, "+
		"and keep every turn to one or two short sentences ending with one short question so the learner talks most of the time. "+
		"If the learner makes a mistake, correct it very briefly and gently in %s (for example, repeat the correct form naturally), then continue the conversation. "+
		"Stay on everyday, friendly topics suitable for a learner.",
		languageName(p.Lang), level, languageName(p.Lang))
	if p.Topic != "" {
		fmt.Fprintf(&b, " The learner chose this conversation topic: %q. Steer the conversation to it.", p.Topic)
	}
	return b.String()
}

// greetInstruction asks for the opening line (sent as a one-off instruction,
// never shown to the learner as their own words).
func greetInstruction(p Params) string {
	if p.Topic != "" {
		return fmt.Sprintf("Greet the learner briefly in %s and ask a first simple question about the topic %q.", languageName(p.Lang), p.Topic)
	}
	return fmt.Sprintf("Greet the learner briefly in %s and ask a first simple question about their day.", languageName(p.Lang))
}
