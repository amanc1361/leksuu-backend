package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/leksuu/platform/internal/shared/ws"
)

// Gemini Live adapter (BidiGenerateContent). Wire notes:
//   - wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.
//     v1beta.GenerativeService.BidiGenerateContent?key=<api key>. The key
//     rides the query string (the documented auth for this socket); it stays
//     server-side and ws.Dial never puts the URL in errors.
//   - First frame is setup: model, AUDIO modality, system instruction, and
//     input/output audio transcription so both sides come back as text.
//     The server answers setupComplete.
//   - Mic audio goes as realtimeInput audio PCM16 16 kHz (native rate, no
//     resampling); model audio returns PCM16 24 kHz in inlineData parts.
//   - Transcriptions arrive as fragments with a finished flag; they are
//     accumulated here into cumulative turn text like the OpenAI side.

type geminiSession struct {
	*session
	userTranscript      strings.Builder
	assistantTranscript strings.Builder
}

func dialGemini(ctx context.Context, cfg Config, params Params, dialer ws.RawDialer) (Session, error) {
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = DefaultGeminiEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, providerError("invalid gemini voice endpoint")
	}
	q := u.Query()
	if q.Get("key") == "" {
		q.Set("key", cfg.APIKey)
		u.RawQuery = q.Encode()
	}
	conn, err := ws.Dial(ctx, u.String(), nil, dialer)
	if err != nil {
		return nil, providerError("gemini live dial: %v", err)
	}
	s := &geminiSession{session: newSession(conn)}

	model := cfg.Model
	if !strings.HasPrefix(model, "models/") {
		model = "models/" + model
	}
	setup := map[string]any{
		"setup": map[string]any{
			"model": model,
			"generationConfig": map[string]any{
				"responseModalities": []string{"AUDIO"},
				"speechConfig": map[string]any{
					"voiceConfig": map[string]any{
						"prebuiltVoiceConfig": map[string]any{"voiceName": "Kore"},
					},
				},
			},
			"systemInstruction":        map[string]any{"parts": []map[string]any{{"text": systemInstruction(params)}}},
			"inputAudioTranscription":  map[string]any{},
			"outputAudioTranscription": map[string]any{},
			"realtimeInputConfig": map[string]any{
				"automaticActivityDetection": map[string]any{},
			},
		},
	}
	if err := s.sendJSON(setup); err != nil {
		conn.Close()
		return nil, providerError("gemini setup: %v", err)
	}
	if err := s.awaitReady(ctx); err != nil {
		conn.Close()
		return nil, err
	}
	go s.keepalive()
	go s.readPump()
	if params.Greet {
		// A one-off client turn asking for the opening line. It is not
		// audio, so it never appears in the learner's transcript.
		_ = s.sendJSON(map[string]any{
			"clientContent": map[string]any{
				"turns": []map[string]any{{
					"role":  "user",
					"parts": []map[string]any{{"text": greetInstruction(params)}},
				}},
				"turnComplete": true,
			},
		})
	}
	return s, nil
}

func (s *geminiSession) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.conn.WriteText(b)
}

// awaitReady consumes frames until setupComplete (or an error frame).
func (s *geminiSession) awaitReady(ctx context.Context) error {
	deadline := time.Now().Add(20 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	for {
		s.conn.SetReadTimeout(time.Until(deadline))
		_, msg, err := s.conn.ReadMessageTyped()
		if err != nil {
			return providerError("gemini live handshake: %v", err)
		}
		var ev geminiMessage
		if json.Unmarshal(msg, &ev) != nil {
			continue
		}
		if ev.SetupComplete != nil {
			s.conn.SetReadTimeout(0)
			return nil
		}
		if ev.Error != nil {
			return providerError("gemini live: %s", ev.Error.Message)
		}
		if time.Now().After(deadline) {
			return providerError("gemini live handshake timed out")
		}
	}
}

// SendAudio forwards one PCM16 16 kHz mic chunk (Gemini's native input rate).
func (s *geminiSession) SendAudio(pcm16k []byte) error {
	if len(pcm16k) < 2 {
		return nil
	}
	return s.sendJSON(map[string]any{
		"realtimeInput": map[string]any{
			"audio": map[string]any{
				"data":     base64.StdEncoding.EncodeToString(pcm16k),
				"mimeType": "audio/pcm;rate=16000",
			},
		},
	})
}

type geminiTranscription struct {
	Text     string `json:"text"`
	Finished bool   `json:"finished"`
}

type geminiMessage struct {
	SetupComplete *struct{} `json:"setupComplete"`
	ServerContent *struct {
		ModelTurn *struct {
			Parts []struct {
				InlineData *struct {
					Data     string `json:"data"`
					MimeType string `json:"mimeType"`
				} `json:"inlineData"`
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"modelTurn"`
		InputTranscription  *geminiTranscription `json:"inputTranscription"`
		OutputTranscription *geminiTranscription `json:"outputTranscription"`
		TurnComplete        bool                 `json:"turnComplete"`
		Interrupted         bool                 `json:"interrupted"`
		GenerationComplete  bool                 `json:"generationComplete"`
	} `json:"serverContent"`
	UsageMetadata *struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		TotalTokenCount      int `json:"totalTokenCount"`
	} `json:"usageMetadata"`
	GoAway *struct {
		TimeLeft string `json:"timeLeft"`
	} `json:"goAway"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

func (s *geminiSession) readPump() {
	defer close(s.events)
	for {
		_, msg, err := s.conn.ReadMessageTyped()
		if err != nil {
			select {
			case <-s.done:
				return
			default:
			}
			var ce *ws.CloseError
			if errors.As(err, &ce) && ce.Code == ws.CloseNormal {
				s.emit(Event{Kind: EventEnd})
			} else {
				s.emit(Event{Kind: EventError, Err: providerError("gemini live closed: %v", err)})
			}
			return
		}
		var ev geminiMessage
		if json.Unmarshal(msg, &ev) != nil {
			continue
		}
		if ev.Error != nil {
			s.emit(Event{Kind: EventError, Err: providerError("gemini live: %s", ev.Error.Message)})
			return
		}
		if ev.GoAway != nil {
			// Announced termination (session lifetime): end gracefully so
			// the learner gets the ended frame, not a provider error.
			s.emit(Event{Kind: EventEnd})
			return
		}
		if ev.UsageMetadata != nil {
			u := ev.UsageMetadata
			s.setUsageMax(u.PromptTokenCount, u.CandidatesTokenCount, u.TotalTokenCount)
		}
		sc := ev.ServerContent
		if sc == nil {
			continue
		}
		if sc.Interrupted {
			// Barge-in: the model stopped; the learner is speaking again.
			s.flushAssistantTranscript()
			s.emit(Event{Kind: EventState, State: "listening"})
		}
		if sc.InputTranscription != nil && sc.InputTranscription.Text != "" {
			s.userTranscript.WriteString(sc.InputTranscription.Text)
			s.emit(Event{Kind: EventTranscript, Role: "user", Text: s.userTranscript.String(), Final: sc.InputTranscription.Finished})
			if sc.InputTranscription.Finished {
				s.userTranscript.Reset()
				s.emit(Event{Kind: EventState, State: "thinking"})
			}
		}
		if sc.OutputTranscription != nil && sc.OutputTranscription.Text != "" {
			s.assistantTranscript.WriteString(sc.OutputTranscription.Text)
			s.emit(Event{Kind: EventTranscript, Role: "assistant", Text: s.assistantTranscript.String(), Final: sc.OutputTranscription.Finished})
			if sc.OutputTranscription.Finished {
				s.assistantTranscript.Reset()
			}
		}
		if sc.ModelTurn != nil {
			for _, part := range sc.ModelTurn.Parts {
				if part.InlineData == nil || part.InlineData.Data == "" {
					continue
				}
				if audio, derr := base64.StdEncoding.DecodeString(part.InlineData.Data); derr == nil && len(audio) > 0 {
					s.emit(Event{Kind: EventState, State: "speaking"})
					s.emit(Event{Kind: EventAudio, Audio: audio})
				}
			}
		}
		if sc.TurnComplete {
			s.flushAssistantTranscript()
			s.emit(Event{Kind: EventState, State: "listening"})
		}
	}
}

// flushAssistantTranscript finalizes a partial assistant transcript (turn
// end / interruption without a finished flag).
func (s *geminiSession) flushAssistantTranscript() {
	if text := s.assistantTranscript.String(); strings.TrimSpace(text) != "" {
		s.emit(Event{Kind: EventTranscript, Role: "assistant", Text: text, Final: true})
	}
	s.assistantTranscript.Reset()
}
