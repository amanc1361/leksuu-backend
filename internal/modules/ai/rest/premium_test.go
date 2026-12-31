package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/ai/usecase"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/authn"
)

// countingProvider records whether the model was called at all.
type countingProvider struct{ calls int }

func (p *countingProvider) Name() string { return "counting" }

func (p *countingProvider) Complete(_ context.Context, _, _ string, _ int) (string, domain.TokenUsage, error) {
	p.calls++
	return `{"reply":"Hallo!"}`, domain.TokenUsage{}, nil
}

type premiumFor map[string]bool

func (p premiumFor) RequirePremium(_ context.Context, userID string) error {
	if p[userID] {
		return nil
	}
	return apperr.New("billing.premium_required", apperr.KindForbidden)
}

// The coach is no longer hard-blocked for free users: the subscription only
// picks the cap tier, so both free and premium callers reach the model
// (per-user caps are enforced separately via the usage ledger).
func TestCoachFreeTierNotHardBlocked(t *testing.T) {
	prov := &countingProvider{}
	h := NewHandler(usecase.NewService(prov))
	h.SetPremium(premiumFor{"subscriber": true})
	call := func(user string) int {
		req := httptest.NewRequest(http.MethodPost, "/ai/chat", strings.NewReader(`{"messages":[{"role":"user","content":"Hallo"}],"target_lang":"de","native_lang":"fa","level":"A1"}`))
		req = req.WithContext(authn.NewContext(req.Context(), authn.Principal{Subject: user, Roles: []string{"student"}}))
		rec := httptest.NewRecorder()
		h.Chat(rec, req)
		return rec.Code
	}
	if code := call("free-user"); code != http.StatusOK {
		t.Fatalf("free user: code=%d (want 200, caps instead of hard block)", code)
	}
	if code := call("subscriber"); code != http.StatusOK {
		t.Fatalf("subscriber: code=%d (want 200)", code)
	}
	if prov.calls != 2 {
		t.Fatalf("model calls=%d (want 2)", prov.calls)
	}
}
