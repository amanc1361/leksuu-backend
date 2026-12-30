package rest

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/authn"
	"github.com/leksuu/platform/internal/shared/ratelimit"
	"github.com/leksuu/platform/internal/shared/web"
)

var errRateLimited = apperr.New("auth.rate_limited", apperr.KindRateLimited)

// authLimits holds the per-endpoint buckets. Limits are per process
// (see shared/ratelimit); keys are client IP and, where known, account email.
type authLimits struct {
	loginIP     ratelimit.Limiter // 10/min/IP
	loginEmail  ratelimit.Limiter // 5/min/email (credential stuffing on one account)
	registerIP  ratelimit.Limiter // 5/min/IP
	registerEml ratelimit.Limiter // 3/min/email
	refreshIP   ratelimit.Limiter // 30/min/IP
	passwordIP  ratelimit.Limiter // 10/min/IP
	passwordUsr ratelimit.Limiter // 5/min/user
}

func newAuthLimits() *authLimits {
	return &authLimits{
		loginIP:     ratelimit.New(10, 10),
		loginEmail:  ratelimit.New(5, 5),
		registerIP:  ratelimit.New(5, 5),
		registerEml: ratelimit.New(3, 3),
		refreshIP:   ratelimit.New(30, 30),
		passwordIP:  ratelimit.New(10, 10),
		passwordUsr: ratelimit.New(5, 5),
	}
}

// clientIP is the direct peer address. X-Forwarded-For is NOT trusted: this
// codebase has no trusted-proxy configuration, and honoring the header would
// let attackers rotate fake IPs past the limiter. Behind a reverse proxy all
// requests share the proxy IP, so the per-email/user buckets carry the load.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func rejectLimited(w http.ResponseWriter, r *http.Request, retryAfter interface{ Seconds() float64 }) {
	secs := int(retryAfter.Seconds())
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	web.Error(w, r, errRateLimited)
}

// limitByIPAndEmail wraps login/register: IP bucket plus, when the JSON body
// carries an email, a per-email bucket. The body is restored for the handler.
func limitByIPAndEmail(ipLim, emailLim ratelimit.Limiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := ipLim.Allow("ip:" + clientIP(r)); !ok {
			rejectLimited(w, r, wait)
			return
		}
		if emailLim != nil && r.Body != nil {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
			r.Body = io.NopCloser(bytes.NewReader(body))
			var in struct {
				Email string `json:"email"`
			}
			// Handlers decode case-insensitively into untagged fields too;
			// accept both spellings.
			if json.Unmarshal(body, &in) != nil || in.Email == "" {
				var alt struct {
					Email string `json:"Email"`
				}
				_ = json.Unmarshal(body, &alt)
				in.Email = alt.Email
			}
			if email := strings.ToLower(strings.TrimSpace(in.Email)); email != "" {
				if ok, wait := emailLim.Allow("email:" + email); !ok {
					rejectLimited(w, r, wait)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// limitByIPAndUser wraps authenticated sensitive actions (password change).
func limitByIPAndUser(ipLim, userLim ratelimit.Limiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := ipLim.Allow("ip:" + clientIP(r)); !ok {
			rejectLimited(w, r, wait)
			return
		}
		if p, ok := authn.FromContext(r.Context()); ok && p.Subject != "" {
			if allowed, wait := userLim.Allow("user:" + p.Subject); !allowed {
				rejectLimited(w, r, wait)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
