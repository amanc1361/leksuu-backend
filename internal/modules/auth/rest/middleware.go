// Package rest is the auth module's HTTP delivery layer: handlers, routes, and
// the authentication middleware. No business rules, no user-facing prose.
package rest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/leksuu/platform/internal/modules/auth/domain"
	"github.com/leksuu/platform/internal/modules/auth/usecase"
	"github.com/leksuu/platform/internal/shared/authn"
	"github.com/leksuu/platform/internal/shared/web"
)

const bearerPrefix = "Bearer "

// AccountChecker reports whether a user may still use the API and which roles
// they hold now. The auth service implements it.
type AccountChecker interface {
	AccountState(ctx context.Context, userID string) (active bool, roles []string, err error)
}

// accountTTL bounds how long a looked-up account state is reused. Changes made
// through the admin API invalidate it at once (Forget); the TTL only covers
// changes made outside this process.
const accountTTL = 10 * time.Second

type accountEntry struct {
	active bool
	roles  []string
	at     time.Time
}

// Authenticator validates access tokens and publishes the shared Principal into
// the request context. Exported so other modules can protect their routes with
// the same middleware and read the principal via shared/authn.
//
// Revocation policy: a token's signature and expiry are not enough. With an
// AccountChecker wired, every authenticated request also checks that the
// account is still active and uses its CURRENT roles, so suspending a user or
// removing a role takes effect immediately instead of when the token expires.
type Authenticator struct {
	parser   usecase.AccessTokenParser
	accounts AccountChecker
	// allowLegacyStreamToken permits raw access tokens in WS/SSE query
	// strings. Production wiring leaves it false: only single-use tickets.
	allowLegacyStreamToken bool

	mu      sync.Mutex
	cache   map[string]accountEntry
	tickets map[string]streamTicket
	now     func() time.Time
}

// streamTicket is a single-use, short-lived credential for WS/SSE handshakes
// (browsers cannot set Authorization headers there). Only its hash is kept.
type streamTicket struct {
	principal authn.Principal
	expiresAt time.Time
}

// StreamTicketTTL bounds ticket lifetime.
const StreamTicketTTL = 60 * time.Second

func NewAuthenticator(parser usecase.AccessTokenParser) *Authenticator {
	return &Authenticator{parser: parser, cache: map[string]accountEntry{}, tickets: map[string]streamTicket{}, now: time.Now}
}

// SetAccountChecker wires the account-state source (the auth service).
func (a *Authenticator) SetAccountChecker(c AccountChecker) { a.accounts = c }

// SetAllowLegacyStreamToken enables raw access tokens in stream query strings
// (development only; production requires tickets).
func (a *Authenticator) SetAllowLegacyStreamToken(allow bool) { a.allowLegacyStreamToken = allow }

// IssueStreamTicket handles POST /auth/ws-ticket (behind Require): mints a
// 60-second single-use ticket the client passes as ?ticket= to WS/SSE.
func (a *Authenticator) IssueStreamTicket(w http.ResponseWriter, r *http.Request) {
	p, ok := authn.FromContext(r.Context())
	if !ok {
		web.Error(w, r, domain.ErrUnauthenticated)
		return
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		web.Error(w, r, domain.ErrUnauthenticated)
		return
	}
	ticket := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(ticket))
	now := a.now()
	a.mu.Lock()
	for k, tk := range a.tickets { // opportunistic cleanup
		if now.After(tk.expiresAt) {
			delete(a.tickets, k)
		}
	}
	a.tickets[hex.EncodeToString(sum[:])] = streamTicket{principal: p, expiresAt: now.Add(StreamTicketTTL)}
	a.mu.Unlock()
	web.JSON(w, http.StatusOK, map[string]any{
		"ticket":     ticket,
		"expires_in": int(StreamTicketTTL.Seconds()),
	})
}

// ParseStreamToken authenticates a WS/SSE handshake credential: a single-use
// ticket (consumed here), or — only when legacy mode is enabled
// (non-production) — a raw access token. Account state is re-checked either
// way, so suspension/role changes apply immediately.
func (a *Authenticator) ParseStreamToken(raw string) (authn.Principal, error) {
	if raw == "" {
		return authn.Principal{}, domain.ErrTokenInvalid
	}
	sum := sha256.Sum256([]byte(raw))
	key := hex.EncodeToString(sum[:])
	a.mu.Lock()
	tk, ok := a.tickets[key]
	if ok {
		delete(a.tickets, key) // single use, even if expired
	}
	a.mu.Unlock()
	if ok {
		if a.now().After(tk.expiresAt) {
			return authn.Principal{}, domain.ErrTokenInvalid
		}
		p := tk.principal
		if a.accounts != nil {
			active, roles, err := a.account(context.Background(), p.Subject)
			if err != nil {
				return authn.Principal{}, err
			}
			if !active {
				return authn.Principal{}, domain.ErrTokenInvalid
			}
			p.Roles = roles
		}
		return p, nil
	}
	if a.allowLegacyStreamToken {
		return a.principal(context.Background(), raw)
	}
	return authn.Principal{}, domain.ErrTokenInvalid
}

// Forget drops a cached account state, so a status or role change applies to
// the user's very next request.
func (a *Authenticator) Forget(userID string) {
	a.mu.Lock()
	delete(a.cache, userID)
	a.mu.Unlock()
}

func (a *Authenticator) account(ctx context.Context, userID string) (bool, []string, error) {
	now := a.now()
	a.mu.Lock()
	if e, ok := a.cache[userID]; ok && now.Sub(e.at) < accountTTL {
		a.mu.Unlock()
		return e.active, e.roles, nil
	}
	a.mu.Unlock()
	active, roles, err := a.accounts.AccountState(ctx, userID)
	if err != nil {
		return false, nil, err
	}
	a.mu.Lock()
	a.cache[userID] = accountEntry{active: active, roles: roles, at: now}
	a.mu.Unlock()
	return active, roles, nil
}

// principal validates a raw access token and resolves the caller.
func (a *Authenticator) principal(ctx context.Context, raw string) (authn.Principal, error) {
	claims, err := a.parser.Parse(raw)
	if err != nil {
		return authn.Principal{}, domain.ErrTokenInvalid
	}
	p := authn.Principal{Subject: claims.Subject, Roles: claims.Roles}
	if a.accounts == nil {
		return p, nil
	}
	active, roles, err := a.account(ctx, claims.Subject)
	if err != nil {
		return authn.Principal{}, err
	}
	if !active {
		return authn.Principal{}, domain.ErrTokenInvalid
	}
	p.Roles = roles
	return p, nil
}

func (a *Authenticator) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		if !strings.HasPrefix(header, bearerPrefix) {
			web.Error(w, r, domain.ErrUnauthenticated)
			return
		}
		p, err := a.principal(r.Context(), strings.TrimPrefix(header, bearerPrefix))
		if err != nil {
			web.Error(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(authn.NewContext(r.Context(), p)))
	})
}

// Optional publishes the principal when the request carries a bearer token and
// passes anonymous requests through unchanged. A token that is sent but invalid
// (expired, revoked account) is rejected with 401, so the client refreshes it
// rather than silently being served the anonymous view.
func (a *Authenticator) Optional(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		if !strings.HasPrefix(header, bearerPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		p, err := a.principal(r.Context(), strings.TrimPrefix(header, bearerPrefix))
		if err != nil {
			web.Error(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(authn.NewContext(r.Context(), p)))
	})
}

// ParseToken validates a raw access token (e.g. from a WebSocket query param,
// since browsers cannot set an Authorization header on a WS handshake) and
// returns the resolved principal. Used by modules that must authenticate
// outside the header-based Require middleware. Applies the same account checks.
func (a *Authenticator) ParseToken(raw string) (authn.Principal, error) {
	return a.principal(context.Background(), raw)
}

// RequireRole rejects principals lacking the given role.
func (a *Authenticator) RequireRole(role string, next http.Handler) http.Handler {
	return a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := authn.FromContext(r.Context()); ok && p.HasRole(role) {
			next.ServeHTTP(w, r)
			return
		}
		web.Error(w, r, domain.ErrForbidden)
	}))
}

// RequireLearner admits only learner accounts: teacher and admin accounts are
// kept out of the learning app's APIs (progress, XP, review, coach…).
func (a *Authenticator) RequireLearner(next http.Handler) http.Handler {
	return a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := authn.FromContext(r.Context()); ok && p.AccountType() == authn.AccountLearner {
			next.ServeHTTP(w, r)
			return
		}
		web.Error(w, r, domain.ErrLearnerOnly)
	}))
}

// LearnerGuard is the guard handed to learning-only modules: their Require
// becomes RequireLearner. Admin routes (RequireRole) are unaffected.
type LearnerGuard struct{ *Authenticator }

// Require admits learner accounts only.
func (g LearnerGuard) Require(next http.Handler) http.Handler { return g.RequireLearner(next) }
