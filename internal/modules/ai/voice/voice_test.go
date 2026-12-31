package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/shared/ws"
)

// fakeProvider is a scriptable provider WebSocket server: the handler gets
// the server-side conn and drives the provider half of the protocol.
func fakeProvider(t *testing.T, handler func(t *testing.T, conn *ws.Conn, r *http.Request)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := ws.Upgrade(w, r)
		if err != nil {
			t.Errorf("upgrade: %v", err)
			return
		}
		defer conn.Close()
		conn.SetReadTimeout(10 * time.Second)
		handler(t, conn, r)
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func readJSON(t *testing.T, conn *ws.Conn) map[string]any {
	t.Helper()
	_, msg, err := conn.ReadMessageTyped()
	if err != nil {
		t.Errorf("provider read: %v", err)
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(msg, &out); err != nil {
		t.Errorf("provider frame not JSON: %s", msg)
		return nil
	}
	return out
}

func writeJSON(t *testing.T, conn *ws.Conn, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := conn.WriteText(b); err != nil {
		t.Errorf("provider write: %v", err)
	}
}

// collectEvents drains events until pred matches or timeout.
func collectEvents(t *testing.T, sess Session, want int) []Event {
	t.Helper()
	var out []Event
	deadline := time.After(5 * time.Second)
	for len(out) < want {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatalf("events closed after %d: %+v", len(out), out)
			}
			out = append(out, ev)
		case <-deadline:
			t.Fatalf("timeout after %d events: %+v", len(out), out)
		}
	}
	return out
}

func TestOpenAIAdapter(t *testing.T) {
	audioOut := []byte{0x10, 0x00, 0x20, 0x00}
	endpoint := fakeProvider(t, func(t *testing.T, conn *ws.Conn, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("model") != "gpt-realtime" {
			t.Errorf("model query = %q", r.URL.Query().Get("model"))
		}
		update := readJSON(t, conn)
		if update["type"] != "session.update" {
			t.Errorf("first frame = %v", update["type"])
		}
		sess, _ := update["session"].(map[string]any)
		instructions, _ := sess["instructions"].(string)
		for _, want := range []string{"ONLY in Istanbul Turkish", "CEFR level B1", "at the market"} {
			if !strings.Contains(instructions, want) {
				t.Errorf("instructions missing %q:\n%s", want, instructions)
			}
		}
		audio, _ := sess["audio"].(map[string]any)
		input, _ := audio["input"].(map[string]any)
		transcription, _ := input["transcription"].(map[string]any)
		if transcription["model"] != "whisper-1" || transcription["language"] != "tr" {
			t.Errorf("transcription = %v", transcription)
		}
		format, _ := input["format"].(map[string]any)
		if format["rate"] != float64(24000) {
			t.Errorf("input format = %v, want 24kHz PCM", format)
		}
		writeJSON(t, conn, map[string]any{"type": "session.created"})
		writeJSON(t, conn, map[string]any{"type": "session.updated"})

		// Greeting request, then the learner's resampled mic audio.
		greet := readJSON(t, conn)
		if greet["type"] != "response.create" {
			t.Errorf("greet frame = %v", greet["type"])
		}
		appendFrame := readJSON(t, conn)
		if appendFrame["type"] != "input_audio_buffer.append" {
			t.Errorf("audio frame = %v", appendFrame["type"])
		}
		raw, err := base64.StdEncoding.DecodeString(appendFrame["audio"].(string))
		if err != nil {
			t.Errorf("audio not base64: %v", err)
		}
		// 160 samples @16k -> 240 samples @24k = 480 bytes PCM16.
		if len(raw) != 480 {
			t.Errorf("resampled audio = %d bytes, want 480", len(raw))
		}

		writeJSON(t, conn, map[string]any{"type": "input_audio_buffer.speech_started"})
		writeJSON(t, conn, map[string]any{"type": "conversation.item.input_audio_transcription.delta", "delta": "Mer"})
		writeJSON(t, conn, map[string]any{"type": "conversation.item.input_audio_transcription.delta", "delta": "haba"})
		writeJSON(t, conn, map[string]any{"type": "input_audio_buffer.speech_stopped"})
		writeJSON(t, conn, map[string]any{"type": "conversation.item.input_audio_transcription.completed", "transcript": "Merhaba"})
		writeJSON(t, conn, map[string]any{"type": "response.created"})
		writeJSON(t, conn, map[string]any{"type": "response.output_audio_transcript.delta", "delta": "Merhaba! "})
		writeJSON(t, conn, map[string]any{"type": "response.output_audio.delta", "delta": base64.StdEncoding.EncodeToString(audioOut)})
		writeJSON(t, conn, map[string]any{"type": "response.output_audio_transcript.done", "transcript": "Merhaba! Nasılsın?"})
		writeJSON(t, conn, map[string]any{"type": "response.done", "response": map[string]any{
			"usage": map[string]any{"input_tokens": 300, "output_tokens": 280, "total_tokens": 580},
		}})
		// Keep the socket open until the client closes.
		_, _, _ = conn.ReadMessageTyped()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Dial(ctx, Config{
		Provider: "openai", Model: "gpt-realtime", APIKey: "sk-test", Endpoint: endpoint,
	}, Params{Lang: "tr", Level: "B1", Topic: "at the market", Greet: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	mic := make([]byte, 320) // 160 samples PCM16 @16k
	for i := range mic {
		mic[i] = byte(i)
	}
	if err := sess.SendAudio(mic); err != nil {
		t.Fatal(err)
	}

	events := collectEvents(t, sess, 11)
	var states []string
	var transcripts []Event
	var audio []byte
	for _, ev := range events {
		switch ev.Kind {
		case EventState:
			states = append(states, ev.State)
		case EventTranscript:
			transcripts = append(transcripts, ev)
		case EventAudio:
			audio = append(audio, ev.Audio...)
		default:
			t.Fatalf("unexpected event %+v", ev)
		}
	}
	if strings.Join(states, ",") != "listening,thinking,thinking,speaking,listening" {
		t.Fatalf("states = %v", states)
	}
	wantTranscripts := []Event{
		{Kind: EventTranscript, Role: "user", Text: "Mer"},
		{Kind: EventTranscript, Role: "user", Text: "Merhaba"},
		{Kind: EventTranscript, Role: "user", Text: "Merhaba", Final: true},
		{Kind: EventTranscript, Role: "assistant", Text: "Merhaba! "},
		{Kind: EventTranscript, Role: "assistant", Text: "Merhaba! Nasılsın?", Final: true},
	}
	if len(transcripts) != len(wantTranscripts) {
		t.Fatalf("transcripts = %+v", transcripts)
	}
	for i, want := range wantTranscripts {
		if transcripts[i].Kind != want.Kind || transcripts[i].Role != want.Role ||
			transcripts[i].Text != want.Text || transcripts[i].Final != want.Final {
			t.Fatalf("transcript[%d] = %+v, want %+v", i, transcripts[i], want)
		}
	}
	if string(audio) != string(audioOut) {
		t.Fatalf("audio = %v, want %v", audio, audioOut)
	}
	if u := sess.Usage(); !u.Reported || u.TotalTokens != 580 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestOpenAIAdapterBetaEventNamesAndError(t *testing.T) {
	endpoint := fakeProvider(t, func(t *testing.T, conn *ws.Conn, r *http.Request) {
		_ = readJSON(t, conn) // session.update
		writeJSON(t, conn, map[string]any{"type": "session.updated"})
		writeJSON(t, conn, map[string]any{"type": "response.audio.delta",
			"delta": base64.StdEncoding.EncodeToString([]byte{1, 2})})
		writeJSON(t, conn, map[string]any{"type": "error", "error": map[string]any{
			"message": "rate limited", "code": "rate_limit_exceeded",
		}})
		_, _, _ = conn.ReadMessageTyped()
	})
	sess, err := Dial(context.Background(), Config{
		Provider: "openai", Model: "gpt-realtime", APIKey: "k", Endpoint: endpoint,
	}, Params{Lang: "en", Level: "A1"})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	events := collectEvents(t, sess, 3) // speaking, audio, error
	if events[1].Kind != EventAudio || string(events[1].Audio) != "\x01\x02" {
		t.Fatalf("beta audio event = %+v", events[1])
	}
	if events[2].Kind != EventError || !strings.Contains(events[2].Err.Error(), "rate_limit_exceeded") {
		t.Fatalf("error event = %+v", events[2])
	}
}

func TestOpenAIAdapterHandshakeError(t *testing.T) {
	endpoint := fakeProvider(t, func(t *testing.T, conn *ws.Conn, r *http.Request) {
		_ = readJSON(t, conn)
		writeJSON(t, conn, map[string]any{"type": "error", "error": map[string]any{
			"message": "model not found", "code": "model_not_found",
		}})
		_, _, _ = conn.ReadMessageTyped()
	})
	_, err := Dial(context.Background(), Config{
		Provider: "openai", Model: "nope", APIKey: "k", Endpoint: endpoint,
	}, Params{Lang: "en"})
	if err == nil || !strings.Contains(err.Error(), "model_not_found") {
		t.Fatalf("err = %v, want handshake provider error", err)
	}
}

func TestGeminiAdapter(t *testing.T) {
	audioOut := []byte{0x30, 0x00, 0x40, 0x00}
	endpoint := fakeProvider(t, func(t *testing.T, conn *ws.Conn, r *http.Request) {
		if r.URL.Query().Get("key") != "gem-key" {
			t.Errorf("key query missing")
		}
		frame := readJSON(t, conn)
		setup, _ := frame["setup"].(map[string]any)
		if setup == nil {
			t.Errorf("first frame has no setup: %v", frame)
			return
		}
		if setup["model"] != "models/gemini-3.8-flash-live-preview" {
			t.Errorf("setup model = %v", setup["model"])
		}
		gen, _ := setup["generationConfig"].(map[string]any)
		modalities, _ := gen["responseModalities"].([]any)
		if len(modalities) != 1 || modalities[0] != "AUDIO" {
			t.Errorf("responseModalities = %v", modalities)
		}
		if _, ok := setup["inputAudioTranscription"]; !ok {
			t.Error("inputAudioTranscription missing")
		}
		if _, ok := setup["outputAudioTranscription"]; !ok {
			t.Error("outputAudioTranscription missing")
		}
		sys, _ := setup["systemInstruction"].(map[string]any)
		parts, _ := sys["parts"].([]any)
		text, _ := parts[0].(map[string]any)["text"].(string)
		if !strings.Contains(text, "ONLY in German") || !strings.Contains(text, "CEFR level A2") {
			t.Errorf("system instruction:\n%s", text)
		}
		writeJSON(t, conn, map[string]any{"setupComplete": map[string]any{}})

		greet := readJSON(t, conn)
		if _, ok := greet["clientContent"]; !ok {
			t.Errorf("greet frame = %v", greet)
		}
		audioFrame := readJSON(t, conn)
		realtime, _ := audioFrame["realtimeInput"].(map[string]any)
		audio, _ := realtime["audio"].(map[string]any)
		if audio["mimeType"] != "audio/pcm;rate=16000" {
			t.Errorf("mimeType = %v", audio["mimeType"])
		}
		raw, err := base64.StdEncoding.DecodeString(audio["data"].(string))
		if err != nil || len(raw) != 320 {
			t.Errorf("mic audio forwarded = %d bytes err=%v, want 320 unchanged", len(raw), err)
		}

		writeJSON(t, conn, map[string]any{"serverContent": map[string]any{
			"inputTranscription": map[string]any{"text": "Guten "},
		}})
		writeJSON(t, conn, map[string]any{"serverContent": map[string]any{
			"inputTranscription": map[string]any{"text": "Tag", "finished": true},
		}})
		writeJSON(t, conn, map[string]any{"serverContent": map[string]any{
			"outputTranscription": map[string]any{"text": "Guten Tag!"},
			"modelTurn": map[string]any{"parts": []any{map[string]any{
				"inlineData": map[string]any{
					"data":     base64.StdEncoding.EncodeToString(audioOut),
					"mimeType": "audio/pcm;rate=24000",
				},
			}}},
		}})
		writeJSON(t, conn, map[string]any{
			"serverContent": map[string]any{"turnComplete": true},
			"usageMetadata": map[string]any{
				"promptTokenCount": 200, "candidatesTokenCount": 180, "totalTokenCount": 380,
			},
		})
		_, _, _ = conn.ReadMessageTyped()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := Dial(ctx, Config{
		Provider: "gemini", Model: "gemini-3.8-flash-live-preview", APIKey: "gem-key", Endpoint: endpoint,
	}, Params{Lang: "de", Level: "A2", Greet: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if err := sess.SendAudio(make([]byte, 320)); err != nil {
		t.Fatal(err)
	}

	// user partial, user final, thinking, assistant partial, speaking,
	// audio, assistant final (flush), listening
	events := collectEvents(t, sess, 8)
	var transcripts []Event
	var states []string
	var audio []byte
	for _, ev := range events {
		switch ev.Kind {
		case EventTranscript:
			transcripts = append(transcripts, ev)
		case EventState:
			states = append(states, ev.State)
		case EventAudio:
			audio = append(audio, ev.Audio...)
		default:
			t.Fatalf("unexpected event %+v", ev)
		}
	}
	wantTranscripts := []Event{
		{Kind: EventTranscript, Role: "user", Text: "Guten "},
		{Kind: EventTranscript, Role: "user", Text: "Guten Tag", Final: true},
		{Kind: EventTranscript, Role: "assistant", Text: "Guten Tag!"},
		{Kind: EventTranscript, Role: "assistant", Text: "Guten Tag!", Final: true},
	}
	if len(transcripts) != len(wantTranscripts) {
		t.Fatalf("transcripts = %+v", transcripts)
	}
	for i, want := range wantTranscripts {
		if transcripts[i].Kind != want.Kind || transcripts[i].Role != want.Role ||
			transcripts[i].Text != want.Text || transcripts[i].Final != want.Final {
			t.Fatalf("transcript[%d] = %+v, want %+v", i, transcripts[i], want)
		}
	}
	if strings.Join(states, ",") != "thinking,speaking,listening" {
		t.Fatalf("states = %v", states)
	}
	if string(audio) != string(audioOut) {
		t.Fatalf("audio = %v", audio)
	}
	if u := sess.Usage(); !u.Reported || u.TotalTokens != 380 {
		t.Fatalf("usage = %+v", u)
	}
}

func TestGeminiAdapterGoAwayAndError(t *testing.T) {
	endpoint := fakeProvider(t, func(t *testing.T, conn *ws.Conn, r *http.Request) {
		_ = readJSON(t, conn)
		writeJSON(t, conn, map[string]any{"setupComplete": map[string]any{}})
		writeJSON(t, conn, map[string]any{"goAway": map[string]any{"timeLeft": "5s"}})
		_, _, _ = conn.ReadMessageTyped()
	})
	sess, err := Dial(context.Background(), Config{
		Provider: "gemini", Model: "m", APIKey: "k", Endpoint: endpoint,
	}, Params{Lang: "fr"})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	events := collectEvents(t, sess, 1)
	if events[0].Kind != EventEnd {
		t.Fatalf("goAway event = %+v, want graceful end", events[0])
	}
}

func TestResamplePCM16(t *testing.T) {
	in := make([]byte, 320) // 160 samples
	out := resamplePCM16(in, 16000, 24000)
	if len(out) != 480 {
		t.Fatalf("16k->24k: %d bytes, want 480", len(out))
	}
	if got := resamplePCM16(in, 24000, 24000); len(got) != len(in) {
		t.Fatalf("same rate changed length: %d", len(got))
	}
	if got := resamplePCM16(nil, 16000, 24000); len(got) != 0 {
		t.Fatalf("empty input: %d bytes", len(got))
	}
}

func TestDialRequiresKeyAndKnownProvider(t *testing.T) {
	if _, err := Dial(context.Background(), Config{Provider: "openai", Model: "m"}, Params{Lang: "en"}); err == nil {
		t.Fatal("missing key must fail")
	}
	if _, err := Dial(context.Background(), Config{Provider: "claude", Model: "m", APIKey: "k"}, Params{Lang: "en"}); err == nil {
		t.Fatal("unknown provider must fail")
	}
}

// The provider socket must honor the admin egress proxy: dial the fake
// provider through an HTTP CONNECT proxy and complete the handshake.
func TestDialThroughHTTPProxy(t *testing.T) {
	endpoint := fakeProvider(t, func(t *testing.T, conn *ws.Conn, r *http.Request) {
		_ = readJSON(t, conn) // session.update
		writeJSON(t, conn, map[string]any{"type": "session.updated"})
		_, _, _ = conn.ReadMessageTyped()
	})
	var sawConnect string
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawConnect = r.Method + " " + r.Host
		hj := w.(http.Hijacker)
		client, brw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		upstream, err := net.Dial("tcp", r.Host)
		if err != nil {
			return
		}
		defer upstream.Close()
		fmt.Fprint(brw, "HTTP/1.1 200 Connection Established\r\n\r\n")
		brw.Flush()
		go io.Copy(upstream, brw)
		io.Copy(client, upstream)
	}))
	defer proxySrv.Close()

	sess, err := Dial(context.Background(), Config{
		Provider: "openai", Model: "gpt-realtime", APIKey: "k",
		Endpoint: endpoint, ProxyURL: proxySrv.URL,
	}, Params{Lang: "en", Level: "A1"})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if !strings.HasPrefix(sawConnect, "CONNECT 127.0.0.1:") {
		t.Fatalf("proxy saw %q, want CONNECT to provider", sawConnect)
	}
}
