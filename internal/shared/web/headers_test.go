package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSecurityHeaders(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, prod := range []bool{false, true} {
		rec := httptest.NewRecorder()
		SecurityHeaders(prod, ok).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		h := rec.Header()
		for name, want := range map[string]string{
			"X-Content-Type-Options": "nosniff",
			"X-Frame-Options":        "DENY",
			"Referrer-Policy":        "no-referrer",
		} {
			if h.Get(name) != want {
				t.Fatalf("prod=%v %s=%q want %q", prod, name, h.Get(name), want)
			}
		}
		if h.Get("Content-Security-Policy") == "" {
			t.Fatalf("prod=%v missing CSP", prod)
		}
		if prod && h.Get("Strict-Transport-Security") == "" {
			t.Fatal("production missing HSTS")
		}
		if !prod && h.Get("Strict-Transport-Security") != "" {
			t.Fatal("HSTS must not be sent outside production")
		}
	}
}
