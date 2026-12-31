package rest

import (
	"context"
	"net/http"

	aidomain "github.com/leksuu/platform/internal/modules/ai/domain"
)

type Guard interface {
	Require(next http.Handler) http.Handler
}

// Premium reports whether the user has an active subscription (billing
// satisfies it). It decides the cap tier; it no longer hard-blocks scoring.
type Premium interface {
	RequirePremium(ctx context.Context, userID string) error
}

// Quota enforces and records per-user AI caps (the ai service satisfies
// it). ReserveQuota checks caps and records usage atomically, before the
// billable provider call; the returned reservation is then Settled with
// the real token usage or Released when scoring consumed nothing.
type Quota interface {
	ReserveQuota(ctx context.Context, userID, tier, feature, provider string, units int) (aidomain.Reservation, error)
}

func (h *Handler) Mount(mux *http.ServeMux, prefix string, guard Guard) {
	mux.Handle("POST "+prefix+"/pronunciation/score", guard.Require(http.HandlerFunc(h.Score)))
	mux.Handle("GET "+prefix+"/pronunciation/capabilities", guard.Require(http.HandlerFunc(h.Capabilities)))
	mux.Handle("GET "+prefix+"/pronunciation/scores", guard.Require(http.HandlerFunc(h.Scores)))
	mux.Handle("GET "+prefix+"/pronunciation/summary", guard.Require(http.HandlerFunc(h.Summary)))
}
