package rest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/leksuu/platform/internal/modules/auth/repo"
	"github.com/leksuu/platform/internal/modules/auth/security"
	"github.com/leksuu/platform/internal/modules/auth/usecase"
	"github.com/leksuu/platform/internal/shared/authn"
)

func testAuthStack() (*Handler, *Authenticator, *usecase.Service) {
	jwt := security.NewJWT([]byte("test-secret"), 15*time.Minute, time.Now)
	svc := usecase.NewService(repo.NewMemoryUserRepo(), repo.NewMemoryTokenRepo(),
		security.NewPasswordHasher(), jwt, security.NewRefreshFactory(), time.Now,
		usecase.Config{RefreshTTL: 24 * time.Hour})
	authnMw := NewAuthenticator(jwt)
	authnMw.SetAccountChecker(svc)
	return NewHandler(svc), authnMw, svc
}

func TestLoginRateLimitedPerEmail(t *testing.T) {
	h, authnMw, _ := testAuthStack()
	mux := http.NewServeMux()
	h.Mount(mux, "/api/v1", authnMw)
	login := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
			strings.NewReader(`{"email":"victim@x.com","password":"wrong-password"}`))
		req.RemoteAddr = "203.0.113.7:1234"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	for i := 0; i < 5; i++ {
		if rec := login(); rec.Code == http.StatusTooManyRequests {
			t.Fatalf("attempt %d limited too early", i+1)
		}
	}
	rec := login()
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("6th attempt: want 429, got %d", rec.Code)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Fatal("429 must carry Retry-After")
	}
}

func TestStreamTicketSingleUseAndLegacyGate(t *testing.T) {
	_, authnMw, svc := testAuthStack()
	ctx := t.Context()
	u, err := svc.Register(ctx, usecase.RegisterInput{Email: "a@x.com", Password: "password123"})
	if err != nil {
		t.Fatal(err)
	}
	pair, err := svc.Login(ctx, "a@x.com", "password123", "d1")
	if err != nil {
		t.Fatal(err)
	}
	// Raw access token in query: rejected by default (production behavior).
	if _, err := authnMw.ParseStreamToken(pair.AccessToken); err == nil {
		t.Fatal("raw access token accepted as stream credential")
	}
	// Issue a ticket through the handler.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/ws-ticket", nil)
	req = req.WithContext(authn.NewContext(req.Context(), authn.Principal{Subject: u.ID, Roles: []string{"student"}}))
	rec := httptest.NewRecorder()
	authnMw.IssueStreamTicket(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ticket issue: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Ticket string `json:"ticket"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Ticket == "" {
		t.Fatalf("bad ticket response: %v %s", err, rec.Body.String())
	}
	p, err := authnMw.ParseStreamToken(out.Ticket)
	if err != nil || p.Subject != u.ID {
		t.Fatalf("ticket redeem failed: %+v %v", p, err)
	}
	if _, err := authnMw.ParseStreamToken(out.Ticket); err == nil {
		t.Fatal("ticket redeemed twice")
	}
	// Legacy mode (non-production) accepts the raw token.
	authnMw.SetAllowLegacyStreamToken(true)
	if _, err := authnMw.ParseStreamToken(pair.AccessToken); err != nil {
		t.Fatalf("legacy stream token rejected: %v", err)
	}
}
