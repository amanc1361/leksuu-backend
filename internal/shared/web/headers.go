package web

import "net/http"

// SecurityHeaders sets conservative response headers on every API response.
// The backend serves JSON/media only (no HTML app), so a strict CSP is safe:
// nothing may load or frame it. HSTS is added only in production, where the
// site is expected to be HTTPS end-to-end (directly or via proxy).
func SecurityHeaders(production bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if production {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}
