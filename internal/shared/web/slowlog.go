package web

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// SlowRequestThreshold is the duration above which a request is logged.
// Ordinary requests are not access-logged at all (volume); only the slow
// tail is, so latency regressions are visible in production logs.
const SlowRequestThreshold = time.Second

// SlowRequests logs one structured line per request slower than threshold:
// method, path, status and duration only — never the query string (stream
// tickets ride there), headers or bodies. Streaming responses (SSE) and
// hijacked connections (WebSocket) are excluded: their duration is the
// session length, not request latency.
func SlowRequests(logger *slog.Logger, threshold time.Duration, next http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	if threshold <= 0 {
		threshold = SlowRequestThreshold
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		dur := time.Since(start)
		if dur < threshold || sw.hijacked || sw.Header().Get("Content-Type") == "text/event-stream" {
			return
		}
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		logger.Warn("slow request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", status,
			"duration_ms", dur.Milliseconds(),
		)
	})
}

// statusWriter records the response status while preserving the optional
// interfaces handlers rely on: Flusher (SSE), Hijacker (WebSocket),
// ReaderFrom (sendfile for media downloads) and Unwrap (ResponseController
// deadlines). Hiding any of these would silently break those paths.
type statusWriter struct {
	http.ResponseWriter
	status   int
	hijacked bool
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, src)
}

func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("web: response writer does not support hijacking")
	}
	conn, brw, err := hj.Hijack()
	if err == nil {
		w.hijacked = true
	}
	return conn, brw, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
