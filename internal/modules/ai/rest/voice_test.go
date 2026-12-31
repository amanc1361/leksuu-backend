package rest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	airepo "github.com/leksuu/platform/internal/modules/ai/repo"
	"github.com/leksuu/platform/internal/modules/ai/usecase"
	"github.com/leksuu/platform/internal/modules/ai/voice"
	settingsdomain "github.com/leksuu/platform/internal/modules/settings/domain"
	"github.com/leksuu/platform/internal/shared/authn"
	"github.com/leksuu/platform/internal/shared/ws"
)

type staticSettings struct{ ai settingsdomain.AISettings }

func (s staticSettings) AISettings(context.Context) (settingsdomain.AISettings, error) {
	return s.ai, nil
}

// ticketParser maps ticket strings to principals; anything else is invalid.
type ticketParser map[string]authn.Principal

func (p ticketParser) ParseStreamToken(raw string) (authn.Principal, error) {
	if principal, ok := p[raw]; ok {
		return principal, nil
	}
	return authn.Principal{}, errors.New("invalid ticket")
}

// fakeVoiceSession is an in-memory voice.Session driven by the test.
type fakeVoiceSession struct {
	events chan voice.Event
	mu     sync.Mutex
	audio  [][]byte
	closed bool
}

func newFakeVoiceSession() *fakeVoiceSession {
	return &fakeVoiceSession{events: make(chan voice.Event, 16)}
}

func (f *fakeVoiceSession) SendAudio(pcm []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audio = append(f.audio, append([]byte(nil), pcm...))
	return nil
}
func (f *fakeVoiceSession) Events() <-chan voice.Event { return f.events }
func (f *fakeVoiceSession) Usage() domain.TokenUsage   { return domain.TokenUsage{} }
func (f *fakeVoiceSession) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

type voiceHarness struct {
	handler *Handler
	svc     *usecase.Service
	repo    *airepo.MemoryUsageRepo
	server  *httptest.Server
	session *fakeVoiceSession
	dialErr error
	params  voice.Params
}

func newVoiceHarness(t *testing.T, cfg settingsdomain.AISettings) *voiceHarness {
	t.Helper()
	svc := usecase.NewService(nil)
	svc.SetSettingsProvider(staticSettings{cfg})
	repo := airepo.NewMemoryUsageRepo()
	svc.SetUsageRepository(repo)
	h := NewHandler(svc)
	h.SetPremium(premiumFor{"u1": true, "u2": true})
	h.SetTokenParser(ticketParser{
		"ticket-u1":      {Subject: "u1", Roles: []string{"student"}},
		"ticket-u2":      {Subject: "u2", Roles: []string{"student"}},
		"ticket-teacher": {Subject: "t1", Roles: []string{"teacher"}},
	})
	harness := &voiceHarness{handler: h, svc: svc, repo: repo, session: newFakeVoiceSession()}
	h.voiceDial = func(_ context.Context, _ voice.Config, params voice.Params) (voice.Session, error) {
		harness.params = params
		if harness.dialErr != nil {
			return nil, harness.dialErr
		}
		return harness.session, nil
	}
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/ai/voice/ws", http.HandlerFunc(h.VoiceWS))
	harness.server = httptest.NewServer(mux)
	t.Cleanup(harness.server.Close)
	return harness
}

func relayCfg() settingsdomain.AISettings {
	cfg := settingsdomain.DefaultAISettings()
	cfg.Voice.Enabled = true
	cfg.Voice.Provider = "openai"
	cfg.Voice.APIKey = "voice-key"
	cfg.Voice.SessionMaxMin = 15
	return cfg
}

func (h *voiceHarness) dial(t *testing.T, query string) *ws.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(h.server.URL, "http") + "/api/v1/ai/voice/ws?" + query
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := ws.Dial(ctx, url, nil, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", query, err)
	}
	conn.SetReadTimeout(5 * time.Second)
	t.Cleanup(func() { conn.Close() })
	return conn
}

type frame struct {
	typ  ws.MessageType
	data []byte
	json map[string]any
}

func readFrame(t *testing.T, conn *ws.Conn) frame {
	t.Helper()
	typ, data, err := conn.ReadMessageTyped()
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	f := frame{typ: typ, data: data}
	if typ == ws.TextMessage {
		if err := json.Unmarshal(data, &f.json); err != nil {
			t.Fatalf("text frame not JSON: %s", data)
		}
	}
	return f
}

// readUntilClose reads frames until the server closes, returning them and
// the close code.
func readUntilClose(t *testing.T, conn *ws.Conn) ([]frame, int) {
	t.Helper()
	var frames []frame
	for {
		typ, data, err := conn.ReadMessageTyped()
		if err != nil {
			var ce *ws.CloseError
			if errors.As(err, &ce) {
				return frames, ce.Code
			}
			t.Fatalf("read: %v (frames so far %+v)", err, frames)
		}
		f := frame{typ: typ, data: data}
		if typ == ws.TextMessage {
			_ = json.Unmarshal(data, &f.json)
		}
		frames = append(frames, f)
	}
}

func TestVoiceRelayHappyPath(t *testing.T) {
	h := newVoiceHarness(t, relayCfg())
	conn := h.dial(t, "ticket=ticket-u1&lang=de&level=a2&topic=travel")

	ready := readFrame(t, conn)
	if ready.json["type"] != "ready" || ready.json["provider"] != "openai" {
		t.Fatalf("ready frame = %s", ready.data)
	}
	// premium: daily cap 10 binds -> session_max 600s, remaining 10.
	if ready.json["session_max_sec"] != float64(600) || ready.json["remaining_min"] != float64(10) {
		t.Fatalf("ready limits = %s", ready.data)
	}
	if state := readFrame(t, conn); state.json["type"] != "state" || state.json["state"] != "listening" {
		t.Fatalf("state frame = %s", state.data)
	}
	if h.params.Lang != "de" || h.params.Level != "A2" || h.params.Topic != "travel" || !h.params.Greet {
		t.Fatalf("dial params = %+v", h.params)
	}

	// Mic audio forwards to the provider.
	mic := []byte{1, 2, 3, 4}
	if err := conn.WriteBinary(mic); err != nil {
		t.Fatal(err)
	}
	// Provider events forward to the client: transcript, state, audio.
	h.session.events <- voice.Event{Kind: voice.EventTranscript, Role: "user", Text: "Hallo", Final: true}
	h.session.events <- voice.Event{Kind: voice.EventState, State: "thinking"}
	h.session.events <- voice.Event{Kind: voice.EventAudio, Audio: []byte{9, 9, 9, 9}}
	h.session.events <- voice.Event{Kind: voice.EventTranscript, Role: "assistant", Text: "Hallo! Wie geht es?", Final: true}
	h.session.events <- voice.Event{Kind: voice.EventState, State: "listening"}

	if f := readFrame(t, conn); f.json["type"] != "transcript" || f.json["role"] != "user" ||
		f.json["text"] != "Hallo" || f.json["final"] != true {
		t.Fatalf("user transcript = %s", f.data)
	}
	if f := readFrame(t, conn); f.json["state"] != "thinking" {
		t.Fatalf("thinking frame = %s", f.data)
	}
	if f := readFrame(t, conn); f.json["state"] != "speaking" {
		t.Fatalf("speaking frame = %s", f.data)
	}
	if f := readFrame(t, conn); f.typ != ws.BinaryMessage || string(f.data) != "\x09\x09\x09\x09" {
		t.Fatalf("audio frame typ=%v data=%v", f.typ, f.data)
	}
	if f := readFrame(t, conn); f.json["role"] != "assistant" || f.json["final"] != true {
		t.Fatalf("assistant transcript = %s", f.data)
	}
	if f := readFrame(t, conn); f.json["state"] != "listening" {
		t.Fatalf("listening frame = %s", f.data)
	}

	// Graceful stop: ended frame, close 1000, ledger charges 1 minute
	// (ceil of a few seconds) and releases the other 9 reserved.
	if err := conn.WriteText([]byte(`{"type":"stop"}`)); err != nil {
		t.Fatal(err)
	}
	frames, code := readUntilClose(t, conn)
	if code != ws.CloseNormal {
		t.Fatalf("close code = %d, want 1000", code)
	}
	if len(frames) != 1 || frames[0].json["type"] != "ended" {
		t.Fatalf("frames = %+v, want single ended", frames)
	}
	if frames[0].json["remaining_min"] != float64(9) {
		t.Fatalf("ended remaining = %s, want 9", frames[0].data)
	}
	month, _ := h.repo.TotalsSince(context.Background(), "u1", time.Now().AddDate(0, -1, 0))
	if month.Units[domain.FeatureVoice] != 1 {
		t.Fatalf("ledger voice units = %d, want 1", month.Units[domain.FeatureVoice])
	}
	// The handler closes the provider session in its deferred settle,
	// just after the ended frame: poll briefly.
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.session.mu.Lock()
		closed := h.session.closed
		audio := h.session.audio
		h.session.mu.Unlock()
		if closed {
			if len(audio) != 1 || string(audio[0]) != string(mic) {
				t.Fatalf("provider received audio %v", audio)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("provider session not closed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestVoiceRelayAuthAndValidation(t *testing.T) {
	h := newVoiceHarness(t, relayCfg())
	base := h.server.URL + "/api/v1/ai/voice/ws?"
	for name, query := range map[string]string{
		"bad ticket":   "ticket=nope&lang=en",
		"no ticket":    "lang=en",
		"teacher":      "ticket=ticket-teacher&lang=en",
		"bad lang":     "ticket=ticket-u1&lang=es",
		"missing lang": "ticket=ticket-u1",
		"bad level":    "ticket=ticket-u1&lang=en&level=D1",
		"long topic":   "ticket=ticket-u1&lang=en&topic=" + strings.Repeat("x", 81),
	} {
		resp, err := http.Get(base + query) //nolint:bodyclose // closed below
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusSwitchingProtocols || resp.StatusCode == http.StatusOK {
			t.Fatalf("%s: status %d, want rejection before upgrade", name, resp.StatusCode)
		}
	}
}

func TestVoiceRelayDisabledQuotaBusy(t *testing.T) {
	// Disabled.
	cfg := relayCfg()
	cfg.Voice.Enabled = false
	h := newVoiceHarness(t, cfg)
	conn := h.dial(t, "ticket=ticket-u1&lang=en")
	frames, code := readUntilClose(t, conn)
	if code != ws.ClosePolicy || len(frames) != 1 || frames[0].json["code"] != "ai.disabled" {
		t.Fatalf("disabled: code=%d frames=%+v", code, frames)
	}

	// Quota exhausted.
	h = newVoiceHarness(t, relayCfg())
	h.svc.RecordUsage(context.Background(), "u1", domain.FeatureVoice, "openai", 10)
	conn = h.dial(t, "ticket=ticket-u1&lang=en")
	frames, code = readUntilClose(t, conn)
	if code != ws.ClosePolicy || len(frames) != 1 || frames[0].json["code"] != "ai.quota_exceeded" {
		t.Fatalf("quota: code=%d frames=%+v", code, frames)
	}

	// Busy: first session held open, second for same user rejected,
	// another user admitted.
	h = newVoiceHarness(t, relayCfg())
	first := h.dial(t, "ticket=ticket-u1&lang=en")
	_ = readFrame(t, first) // ready
	_ = readFrame(t, first) // listening
	second := h.dial(t, "ticket=ticket-u1&lang=en")
	frames, code = readUntilClose(t, second)
	if code != ws.ClosePolicy || len(frames) != 1 || frames[0].json["code"] != "ai.voice_busy" {
		t.Fatalf("busy: code=%d frames=%+v", code, frames)
	}
	// Give the second user their own provider session.
	h.session = newFakeVoiceSession()
	other := h.dial(t, "ticket=ticket-u2&lang=fr")
	if f := readFrame(t, other); f.json["type"] != "ready" {
		t.Fatalf("other user frame = %s", f.data)
	}
	_ = other.WriteText([]byte(`{"type":"stop"}`))
	_, _ = readUntilClose(t, other)
	_ = first.WriteText([]byte(`{"type":"stop"}`))
	_, _ = readUntilClose(t, first)
}

func TestVoiceRelayProviderDialFailureReleasesReservation(t *testing.T) {
	h := newVoiceHarness(t, relayCfg())
	h.dialErr = errors.New("provider unreachable")
	conn := h.dial(t, "ticket=ticket-u1&lang=en")
	frames, code := readUntilClose(t, conn)
	if code != ws.CloseInternalError || len(frames) != 1 || frames[0].json["code"] != "ai.provider_error" {
		t.Fatalf("dial failure: code=%d frames=%+v", code, frames)
	}
	month, _ := h.repo.TotalsSince(context.Background(), "u1", time.Now().AddDate(0, -1, 0))
	if month.Units[domain.FeatureVoice] != 0 || month.EstCostMicroUSD != 0 {
		t.Fatalf("ledger after dial failure: units=%d cost=%d, want 0/0",
			month.Units[domain.FeatureVoice], month.EstCostMicroUSD)
	}
}

func TestVoiceRelayProviderErrorMidSession(t *testing.T) {
	h := newVoiceHarness(t, relayCfg())
	conn := h.dial(t, "ticket=ticket-u1&lang=en")
	_ = readFrame(t, conn)
	_ = readFrame(t, conn)
	h.session.events <- voice.Event{Kind: voice.EventError, Err: errors.New("boom")}
	frames, code := readUntilClose(t, conn)
	if code != ws.CloseInternalError || len(frames) != 1 || frames[0].json["code"] != "ai.provider_error" {
		t.Fatalf("provider error: code=%d frames=%+v", code, frames)
	}
	// Charged only the elapsed time (1 minute ceil), rest released.
	month, _ := h.repo.TotalsSince(context.Background(), "u1", time.Now().AddDate(0, -1, 0))
	if month.Units[domain.FeatureVoice] != 1 {
		t.Fatalf("ledger units = %d, want 1", month.Units[domain.FeatureVoice])
	}
}

func TestVoiceRelayCutoffAndIdleTimeout(t *testing.T) {
	// Hard cutoff at the reserved duration (shrunk via the test hook).
	h := newVoiceHarness(t, relayCfg())
	h.handler.voicePlanHook = func(plan *usecase.VoicePlan) {
		plan.MaxDuration = 300 * time.Millisecond
		plan.IdleTimeout = time.Minute
	}
	conn := h.dial(t, "ticket=ticket-u1&lang=en")
	_ = readFrame(t, conn) // ready
	_ = readFrame(t, conn) // listening
	frames, code := readUntilClose(t, conn)
	if code != ws.ClosePolicy || len(frames) != 1 || frames[0].json["code"] != "ai.session_timeout" {
		t.Fatalf("cutoff: code=%d frames=%+v", code, frames)
	}

	// Idle: no client audio within the idle window.
	h = newVoiceHarness(t, relayCfg())
	h.handler.voicePlanHook = func(plan *usecase.VoicePlan) {
		plan.IdleTimeout = 300 * time.Millisecond
	}
	conn = h.dial(t, "ticket=ticket-u1&lang=en")
	_ = readFrame(t, conn)
	_ = readFrame(t, conn)
	frames, code = readUntilClose(t, conn)
	if code != ws.ClosePolicy || len(frames) != 1 || frames[0].json["code"] != "ai.session_timeout" {
		t.Fatalf("idle: code=%d frames=%+v", code, frames)
	}
	if msg, _ := frames[0].json["message"].(string); !strings.Contains(msg, "idle") {
		t.Fatalf("idle message = %q", msg)
	}
}
