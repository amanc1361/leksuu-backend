package web

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func slowLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, nil))
}

func TestSlowRequestsLogsOnlySlow(t *testing.T) {
	var buf bytes.Buffer
	h := SlowRequests(slowLogger(&buf), 20*time.Millisecond, http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/slow" {
				time.Sleep(40 * time.Millisecond)
			}
			w.WriteHeader(http.StatusTeapot)
			_, _ = w.Write([]byte("ok"))
		}))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/fast", nil))
	if buf.Len() != 0 {
		t.Fatalf("fast request was logged: %s", buf.String())
	}

	// The query string must never reach the log (stream tickets ride there).
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/slow?ticket=secret-value", nil))
	out := buf.String()
	for _, want := range []string{`"msg":"slow request"`, `"method":"POST"`, `"path":"/slow"`, `"status":418`, `"duration_ms":`} {
		if !strings.Contains(out, want) {
			t.Fatalf("slow log missing %s: %s", want, out)
		}
	}
	if strings.Contains(out, "secret-value") || strings.Contains(out, "ticket") {
		t.Fatalf("query string leaked into slow log: %s", out)
	}
}

func TestSlowRequestsSkipsStreamsAndPreservesFlusher(t *testing.T) {
	var buf bytes.Buffer
	h := SlowRequests(slowLogger(&buf), time.Millisecond, http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			flusher, ok := w.(http.Flusher)
			if !ok {
				t.Error("wrapped writer lost http.Flusher (SSE would break)")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(": connected\n\n"))
			flusher.Flush()
			time.Sleep(5 * time.Millisecond)
		}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stream", nil))
	if !rec.Flushed {
		t.Fatal("flush did not reach the underlying writer")
	}
	if buf.Len() != 0 {
		t.Fatalf("SSE stream was logged as a slow request: %s", buf.String())
	}
}

func TestSlowRequestsImplicitStatus(t *testing.T) {
	var buf bytes.Buffer
	h := SlowRequests(slowLogger(&buf), time.Millisecond, http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(3 * time.Millisecond)
			_, _ = w.Write([]byte("ok")) // implicit 200
		}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil))
	if !strings.Contains(buf.String(), `"status":200`) {
		t.Fatalf("implicit status not logged as 200: %s", buf.String())
	}
}
