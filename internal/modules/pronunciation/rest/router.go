package rest

import (
	"context"
	"net/http"
)

type Guard interface {
	Require(next http.Handler) http.Handler
}

// Premium reports whether the user has an active subscription (billing
// satisfies it). It decides the cap tier; it no longer hard-blocks scoring.
type Premium interface {
	RequirePremium(ctx context.Context, userID string) error
}

// Quota enforces and records per-user AI caps (the ai service satisfies it).
type Quota interface {
	// ReserveQuota checks caps and records usage atomically; release undoes
	// the reservation when scoring fails.
	ReserveQuota(ctx context.Context, userID, tier, feature, provider string, units int) (release func(), err error)
}

func (h *Handler) Mount(mux *http.ServeMux, prefix string, guard Guard) {
	mux.Handle("POST "+prefix+"/pronunciation/score", guard.Require(http.HandlerFunc(h.Score)))
	mux.Handle("GET "+prefix+"/pronunciation/capabilities", guard.Require(http.HandlerFunc(h.Capabilities)))
	mux.Handle("GET "+prefix+"/pronunciation/scores", guard.Require(http.HandlerFunc(h.Scores)))
	mux.Handle("GET "+prefix+"/pronunciation/summary", guard.Require(http.HandlerFunc(h.Summary)))
}
