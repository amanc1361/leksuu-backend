package rest

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/ai/usecase"
	"github.com/leksuu/platform/internal/modules/ai/voice"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/authn"
	"github.com/leksuu/platform/internal/shared/web"
	"github.com/leksuu/platform/internal/shared/ws"
)

// Live voice relay protocol (frontend contract):
//
//	GET /api/v1/ai/voice/ws?ticket=<ws-ticket>&lang=en|de|fr|tr
//	    [&level=A1..C2][&topic=<max 80 chars>]
//
// Server -> client JSON text frames: ready / transcript / state / error /
// ended. Client -> server binary frames are PCM16 mono 16 kHz mic chunks;
// {"type":"stop"} ends gracefully. Server -> client binary frames are PCM16
// mono 24 kHz model audio. Normal end: ended frame, then close 1000.
// Errors: error frame, then close 1008 (policy: disabled, quota, busy,
// timeout) or 1011 (provider failure).
//
// Auth is the single-use ws-ticket (browsers cannot set WS headers), the
// same credential as rtc signaling. Provider keys never leave the server.

// TokenParser validates a single-use stream ticket from the query string.
type TokenParser interface {
	ParseStreamToken(raw string) (authn.Principal, error)
}

// SetTokenParser wires ws-ticket verification for the voice relay.
func (h *Handler) SetTokenParser(p TokenParser) { h.tokens = p }

type voiceFrame struct {
	Type          string `json:"type"`
	Provider      string `json:"provider,omitempty"`
	SessionMaxSec int    `json:"session_max_sec,omitempty"`
	RemainingMin  *int   `json:"remaining_min,omitempty"`
	Role          string `json:"role,omitempty"`
	Text          string `json:"text,omitempty"`
	Final         *bool  `json:"final,omitempty"`
	State         string `json:"state,omitempty"`
	Code          string `json:"code,omitempty"`
	Message       string `json:"message,omitempty"`
	DurationSec   *int   `json:"duration_sec,omitempty"`
}

func intPtr(v int) *int    { return &v }
func boolPtr(v bool) *bool { return &v }

// VoiceWS upgrades to WebSocket and relays one live-voice session.
func (h *Handler) VoiceWS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lang := strings.ToLower(strings.TrimSpace(q.Get("lang")))
	level := strings.ToUpper(strings.TrimSpace(q.Get("level")))
	topic := sanitizeTopic(q.Get("topic"))
	if !validVoiceLang(lang) || !validVoiceLevel(level) || len([]rune(strings.TrimSpace(q.Get("topic")))) > 80 {
		// Validate before consuming the single-use ticket, so a client
		// that fat-fingered a parameter can retry with the same ticket.
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	if h.tokens == nil {
		web.Error(w, r, apperr.ErrInternal)
		return
	}
	principal, err := h.tokens.ParseStreamToken(q.Get("ticket"))
	if err != nil {
		web.Error(w, r, apperr.New("ai.unauthorized", apperr.KindUnauthorized))
		return
	}
	if principal.AccountType() == authn.AccountTeacher {
		web.Error(w, r, apperr.New("ai.forbidden", apperr.KindForbidden))
		return
	}
	tier := "free"
	switch {
	case principal.HasRole(roleAdmin):
		tier = "pro"
	case h.premium == nil:
		tier = "premium"
	case h.premium.RequirePremium(r.Context(), principal.Subject) == nil:
		tier = "premium"
	}

	conn, err := ws.Upgrade(w, r)
	if err != nil {
		slog.WarnContext(r.Context(), "ai voice: websocket upgrade failed",
			"err", err, "proto", r.Proto,
			"upgrade", r.Header.Get("Upgrade"), "connection", r.Header.Get("Connection"))
		web.Error(w, r, apperr.New("ai.upgrade_failed", apperr.KindValidation))
		return
	}
	conn.SetReadTimeout(0) // relay timers (idle/cutoff) govern, not frame gaps
	conn.SetWriteTimeout(10 * time.Second)
	defer conn.Close()

	send := func(f voiceFrame) bool {
		b, _ := json.Marshal(f)
		return conn.WriteText(b) == nil
	}
	sendError := func(code, message string, closeCode int) {
		send(voiceFrame{Type: "error", Code: code, Message: message})
		_ = conn.WriteClose(closeCode, code)
	}

	plan, err := h.svc.PrepareVoiceSession(r.Context(), principal.Subject, tier)
	if err != nil {
		switch {
		case errors.Is(err, usecase.ErrDisabled):
			sendError("ai.disabled", "live voice is not enabled", ws.ClosePolicy)
		case errors.Is(err, usecase.ErrQuotaExceeded):
			sendError("ai.quota_exceeded", "voice minutes for this period are used up", ws.ClosePolicy)
		case errors.Is(err, usecase.ErrVoiceBusy):
			sendError("ai.voice_busy", "a voice session is already active", ws.ClosePolicy)
		case errors.Is(err, usecase.ErrVoiceNotConfigured):
			slog.WarnContext(r.Context(), "ai voice: provider key not configured")
			sendError("ai.provider_error", "voice provider is not configured", ws.CloseInternalError)
		default:
			slog.WarnContext(r.Context(), "ai voice: prepare failed", "err", err)
			sendError("ai.provider_error", "voice session could not start", ws.CloseInternalError)
		}
		return
	}
	// Settle exactly once on every exit path; elapsed stays 0 until the
	// provider is ready, so a dial failure releases the full reservation.
	startedAt := time.Time{}
	var sess voice.Session
	defer func() {
		var elapsed time.Duration
		var usage domain.TokenUsage
		if !startedAt.IsZero() {
			elapsed = time.Since(startedAt)
		}
		if sess != nil {
			usage = sess.Usage()
			_ = sess.Close()
		}
		plan.Settle(elapsed, usage)
	}()

	if h.voicePlanHook != nil {
		h.voicePlanHook(plan)
	}

	dial := h.voiceDial
	if dial == nil {
		dial = voice.Dial
	}
	dialCtx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	sess, err = dial(dialCtx, plan.Config, voice.Params{
		Lang: lang, Level: level, Topic: topic, Greet: true,
	})
	cancel()
	if err != nil {
		slog.WarnContext(r.Context(), "ai voice: provider dial failed",
			"provider", plan.Config.Provider, "model", plan.Config.Model, "err", err)
		sendError("ai.provider_error", "voice provider could not be reached", ws.CloseInternalError)
		return
	}
	startedAt = time.Now()

	if !send(voiceFrame{
		Type:          "ready",
		Provider:      plan.Config.Provider,
		SessionMaxSec: int(plan.MaxDuration / time.Second),
		RemainingMin:  intPtr(plan.RemainingMin),
	}) {
		return
	}
	lastState := ""
	sendState := func(state string) bool {
		if state == lastState {
			return true
		}
		lastState = state
		return send(voiceFrame{Type: "state", State: state})
	}
	if !sendState("listening") {
		return
	}

	// Client read pump.
	type clientMsg struct {
		typ  ws.MessageType
		data []byte
		err  error
	}
	clientMsgs := make(chan clientMsg, 32)
	pumpDone := make(chan struct{})
	defer close(pumpDone)
	go func() {
		for {
			typ, data, err := conn.ReadMessageTyped()
			select {
			case clientMsgs <- clientMsg{typ: typ, data: data, err: err}:
			case <-pumpDone:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	cutoff := time.NewTimer(plan.MaxDuration)
	defer cutoff.Stop()
	idle := time.NewTimer(plan.IdleTimeout)
	defer idle.Stop()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()

	endGracefully := func() {
		elapsed := time.Since(startedAt)
		remaining := plan.Settle(elapsed, sess.Usage())
		send(voiceFrame{Type: "ended", DurationSec: intPtr(int(elapsed.Seconds())), RemainingMin: intPtr(remaining)})
		_ = conn.WriteClose(ws.CloseNormal, "")
	}

	for {
		select {
		case <-cutoff.C:
			// Hard cutoff at the reserved seconds: charge elapsed (the
			// full reservation), tell the client why.
			plan.Settle(time.Since(startedAt), sess.Usage())
			sendError("ai.session_timeout", "session time limit reached", ws.ClosePolicy)
			return
		case <-idle.C:
			plan.Settle(time.Since(startedAt), sess.Usage())
			sendError("ai.session_timeout", "session idle timeout", ws.ClosePolicy)
			return
		case <-ping.C:
			if conn.WritePing() != nil {
				return
			}
		case msg := <-clientMsgs:
			if msg.err != nil {
				return // client went away; deferred settle charges elapsed
			}
			switch msg.typ {
			case ws.BinaryMessage:
				if len(msg.data) == 0 || len(msg.data) > 64<<10 {
					continue // drop empty/oversize chunks, keep the session
				}
				if !idle.Stop() {
					select {
					case <-idle.C:
					default:
					}
				}
				idle.Reset(plan.IdleTimeout)
				if err := sess.SendAudio(msg.data); err != nil {
					slog.WarnContext(r.Context(), "ai voice: provider send failed",
						"provider", plan.Config.Provider, "err", err)
					sendError("ai.provider_error", "voice provider connection lost", ws.CloseInternalError)
					return
				}
			case ws.TextMessage:
				var in struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(msg.data, &in) == nil && in.Type == "stop" {
					endGracefully()
					return
				}
				// Unknown text frames are ignored.
			}
		case ev, ok := <-sess.Events():
			if !ok {
				// Provider stream ended without a terminal event.
				sendError("ai.provider_error", "voice provider connection lost", ws.CloseInternalError)
				return
			}
			switch ev.Kind {
			case voice.EventAudio:
				if !sendState("speaking") || conn.WriteBinary(ev.Audio) != nil {
					return
				}
			case voice.EventTranscript:
				if !send(voiceFrame{
					Type: "transcript", Role: ev.Role, Text: ev.Text, Final: boolPtr(ev.Final),
				}) {
					return
				}
			case voice.EventState:
				if !sendState(ev.State) {
					return
				}
			case voice.EventEnd:
				endGracefully()
				return
			case voice.EventError:
				slog.WarnContext(r.Context(), "ai voice: provider error",
					"provider", plan.Config.Provider, "model", plan.Config.Model, "err", ev.Err)
				sendError("ai.provider_error", "voice provider error", ws.CloseInternalError)
				return
			}
		}
	}
}

func validVoiceLang(lang string) bool {
	switch lang {
	case "en", "de", "fr", "tr":
		return true
	}
	return false
}

func validVoiceLevel(level string) bool {
	switch level {
	case "", "A1", "A2", "B1", "B2", "C1", "C2":
		return true
	}
	return false
}

// sanitizeTopic trims the topic and strips control characters (it lands in
// the provider system instruction verbatim).
func sanitizeTopic(topic string) string {
	topic = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, topic)
	return strings.Join(strings.Fields(topic), " ")
}
