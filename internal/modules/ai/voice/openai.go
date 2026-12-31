package voice

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/leksuu/platform/internal/shared/ws"
)

// OpenAI Realtime adapter. Wire notes (GA Realtime API):
//   - wss://api.openai.com/v1/realtime?model=<model>, Authorization: Bearer.
//   - session.update declares PCM16 24 kHz in/out, server VAD, and input
//     transcription (whisper-1) so the learner's words come back as text.
//   - Mic audio arrives from the relay at 16 kHz and is resampled to 24 kHz
//     here (linear interpolation; speech survives it fine).
//   - Model audio deltas are already PCM16 24 kHz: forwarded as-is.
//   - Both GA (response.output_audio.*) and beta (response.audio.*) event
//     names are accepted, so a model/endpoint pinned to either shape works.

type openAISession struct {
	*session
	userTranscript      strings.Builder
	assistantTranscript strings.Builder
}

func dialOpenAI(ctx context.Context, cfg Config, params Params, dialer ws.RawDialer) (Session, error) {
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = DefaultOpenAIEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, providerError("invalid openai voice endpoint")
	}
	q := u.Query()
	if q.Get("model") == "" {
		q.Set("model", cfg.Model)
		u.RawQuery = q.Encode()
	}
	header := http.Header{"Authorization": {"Bearer " + cfg.APIKey}}
	conn, err := ws.Dial(ctx, u.String(), header, dialer)
	if err != nil {
		return nil, providerError("openai realtime dial: %v", err)
	}
	s := &openAISession{session: newSession(conn)}

	update := map[string]any{
		"type": "session.update",
		"session": map[string]any{
			"type":              "realtime",
			"model":             cfg.Model,
			"output_modalities": []string{"audio"},
			"instructions":      systemInstruction(params),
			"audio": map[string]any{
				"input": map[string]any{
					"format":        map[string]any{"type": "audio/pcm", "rate": 24000},
					"transcription": map[string]any{"model": "whisper-1", "language": params.Lang},
					"turn_detection": map[string]any{
						"type":                "server_vad",
						"threshold":           0.5,
						"prefix_padding_ms":   300,
						"silence_duration_ms": 600,
						"create_response":     true,
						"interrupt_response":  true,
					},
				},
				"output": map[string]any{
					"format": map[string]any{"type": "audio/pcm", "rate": 24000},
					"voice":  "alloy",
				},
			},
		},
	}
	if err := s.sendJSON(update); err != nil {
		conn.Close()
		return nil, providerError("openai session.update: %v", err)
	}
	// Wait for session.updated (or an error) before reporting ready: a bad
	// key/model/instruction set must fail the handshake, not the first turn.
	if err := s.awaitReady(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	go s.keepalive()
	go s.readPump()
	if params.Greet {
		_ = s.sendJSON(map[string]any{
			"type": "response.create",
			"response": map[string]any{
				"instructions": greetInstruction(params),
			},
		})
	}
	return s, nil
}

func (s *openAISession) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.conn.WriteText(b)
}

// awaitReady consumes frames until session.updated. Frames that are not
// readiness signals (session.created, rate_limits.updated, ...) are skipped.
func (s *openAISession) awaitReady(ctx context.Context) error {
	deadline := time.Now().Add(20 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	for {
		s.conn.SetReadTimeout(time.Until(deadline))
		_, msg, err := s.conn.ReadMessageTyped()
		if err != nil {
			return providerError("openai realtime handshake: %v", err)
		}
		var ev struct {
			Type  string `json:"type"`
			Error *struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(msg, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "session.updated":
			s.conn.SetReadTimeout(0)
			return nil
		case "error":
			return providerError("openai realtime: %s", errorText(ev.Error))
		}
		if time.Now().After(deadline) {
			return providerError("openai realtime handshake timed out")
		}
	}
}

func errorText(e *struct {
	Message string `json:"message"`
	Code    string `json:"code"`
}) string {
	if e == nil {
		return "unknown provider error"
	}
	if e.Code != "" {
		return e.Code + ": " + e.Message
	}
	return e.Message
}

// SendAudio resamples one 16 kHz mic chunk to 24 kHz and appends it to the
// provider input buffer (server VAD decides turn boundaries).
func (s *openAISession) SendAudio(pcm16k []byte) error {
	if len(pcm16k) < 2 {
		return nil
	}
	resampled := resamplePCM16(pcm16k, 16000, 24000)
	return s.sendJSON(map[string]any{
		"type":  "input_audio_buffer.append",
		"audio": base64.StdEncoding.EncodeToString(resampled),
	})
}

type openAIEvent struct {
	Type       string `json:"type"`
	Delta      string `json:"delta"`
	Transcript string `json:"transcript"`
	Error      *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
	Response *struct {
		Usage *struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	} `json:"response"`
}

func (s *openAISession) readPump() {
	defer close(s.events)
	for {
		_, msg, err := s.conn.ReadMessageTyped()
		if err != nil {
			select {
			case <-s.done:
				return // we closed it
			default:
			}
			var ce *ws.CloseError
			if errors.As(err, &ce) && ce.Code == ws.CloseNormal {
				s.emit(Event{Kind: EventEnd})
			} else {
				s.emit(Event{Kind: EventError, Err: providerError("openai realtime closed: %v", err)})
			}
			return
		}
		var ev openAIEvent
		if json.Unmarshal(msg, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "input_audio_buffer.speech_started":
			s.userTranscript.Reset()
			s.emit(Event{Kind: EventState, State: "listening"})
		case "input_audio_buffer.speech_stopped":
			s.emit(Event{Kind: EventState, State: "thinking"})
		case "conversation.item.input_audio_transcription.delta":
			s.userTranscript.WriteString(ev.Delta)
			s.emit(Event{Kind: EventTranscript, Role: "user", Text: s.userTranscript.String()})
		case "conversation.item.input_audio_transcription.completed":
			text := ev.Transcript
			if text == "" {
				text = s.userTranscript.String()
			}
			s.userTranscript.Reset()
			if strings.TrimSpace(text) != "" {
				s.emit(Event{Kind: EventTranscript, Role: "user", Text: text, Final: true})
			}
		case "response.created":
			s.assistantTranscript.Reset()
			s.emit(Event{Kind: EventState, State: "thinking"})
		case "response.output_audio.delta", "response.audio.delta":
			if audio, derr := base64.StdEncoding.DecodeString(ev.Delta); derr == nil && len(audio) > 0 {
				s.emit(Event{Kind: EventState, State: "speaking"})
				s.emit(Event{Kind: EventAudio, Audio: audio})
			}
		case "response.output_audio_transcript.delta", "response.audio_transcript.delta":
			s.assistantTranscript.WriteString(ev.Delta)
			s.emit(Event{Kind: EventTranscript, Role: "assistant", Text: s.assistantTranscript.String()})
		case "response.output_audio_transcript.done", "response.audio_transcript.done":
			text := ev.Transcript
			if text == "" {
				text = s.assistantTranscript.String()
			}
			if strings.TrimSpace(text) != "" {
				s.emit(Event{Kind: EventTranscript, Role: "assistant", Text: text, Final: true})
			}
		case "response.done":
			if ev.Response != nil && ev.Response.Usage != nil {
				u := ev.Response.Usage
				s.addUsage(u.InputTokens, u.OutputTokens, u.TotalTokens)
			}
			s.emit(Event{Kind: EventState, State: "listening"})
		case "error":
			s.emit(Event{Kind: EventError, Err: providerError("openai realtime: %s", errorText(ev.Error))})
			return
		}
	}
}

// resamplePCM16 converts mono PCM16 between sample rates with linear
// interpolation. Chunk-boundary artifacts are inaudible at speech rates;
// a stateful filter would be over-engineering for a tutor relay.
func resamplePCM16(in []byte, fromRate, toRate int) []byte {
	n := len(in) / 2
	if n == 0 || fromRate == toRate {
		return in
	}
	outN := n * toRate / fromRate
	out := make([]byte, outN*2)
	sample := func(i int) float64 {
		if i >= n {
			i = n - 1
		}
		return float64(int16(binary.LittleEndian.Uint16(in[i*2:])))
	}
	for i := 0; i < outN; i++ {
		pos := float64(i) * float64(fromRate) / float64(toRate)
		idx := int(pos)
		frac := pos - float64(idx)
		v := sample(idx)*(1-frac) + sample(idx+1)*frac
		binary.LittleEndian.PutUint16(out[i*2:], uint16(int16(v)))
	}
	return out
}
