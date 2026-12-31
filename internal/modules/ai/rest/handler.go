// Package rest exposes the admin AI-authoring endpoint: request a content draft.
package rest

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/leksuu/platform/internal/shared/authn"

	"github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/ai/usecase"
	"github.com/leksuu/platform/internal/modules/ai/voice"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/web"
)

type Handler struct {
	svc     *usecase.Service
	premium Premium
	tokens  TokenParser
	// voiceDial opens a provider session (nil = voice.Dial) and
	// voicePlanHook may adjust a prepared plan; both are test seams.
	voiceDial     func(ctx context.Context, cfg voice.Config, params voice.Params) (voice.Session, error)
	voicePlanHook func(plan *usecase.VoicePlan)
}

func NewHandler(svc *usecase.Service) *Handler { return &Handler{svc: svc} }

// Premium checks the learning subscription. It no longer hard-blocks the
// coach: it only decides the caller's cap tier (free vs premium), and the
// admin-configured per-user caps do the limiting.
type Premium interface {
	RequirePremium(ctx context.Context, userID string) error
}

// SetPremium enables tier detection for the coach caps.
func (h *Handler) SetPremium(p Premium) { h.premium = p }

// caller returns the authenticated user id and cap tier
// ("free" | "premium" | "pro"; admins get pro caps).
func (h *Handler) caller(r *http.Request) (string, string, bool) {
	p, ok := authn.FromContext(r.Context())
	if !ok {
		return "", "", false
	}
	if p.HasRole(roleAdmin) {
		return p.Subject, "pro", true
	}
	if h.premium == nil {
		return p.Subject, "premium", true
	}
	if err := h.premium.RequirePremium(r.Context(), p.Subject); err == nil {
		return p.Subject, "premium", true
	}
	return p.Subject, "free", true
}

// reserveQuota atomically checks caps and records the usage event before
// the billable call. The caller must Settle the reservation with the
// provider's reported usage, or Release it when the call failed before
// consuming anything. Writes the error and returns ok=false when the
// caller is at/over a cap.
func (h *Handler) reserveQuota(w http.ResponseWriter, r *http.Request, userID, tier, feature string) (res domain.Reservation, ok bool) {
	res, err := h.svc.ReserveQuota(r.Context(), userID, tier, feature, "", 1)
	if err != nil {
		web.Error(w, r, err)
		return domain.NoopReservation{}, false
	}
	return res, true
}

// settleOrRelease closes a reservation after a provider call: reported
// usage settles (tokens billed even if the output was unusable); no usage
// plus an error releases the reservation back to the user's caps.
func settleOrRelease(r *http.Request, res domain.Reservation, provider string, usage domain.TokenUsage, err error) {
	if err != nil && !usage.Reported {
		res.Release()
		return
	}
	prov, model := usecase.SplitProviderName(provider)
	res.Settle(r.Context(), prov, model, usage)
}

type Guard interface {
	RequireRole(role string, next http.Handler) http.Handler
	Require(next http.Handler) http.Handler
}

const roleAdmin = "admin"

func (h *Handler) Mount(mux *http.ServeMux, prefix string, guard Guard) {
	mux.Handle("POST "+prefix+"/admin/ai/draft", guard.RequireRole(roleAdmin, http.HandlerFunc(h.Draft)))
	mux.Handle("POST "+prefix+"/admin/ai/vocab", guard.RequireRole(roleAdmin, http.HandlerFunc(h.Vocab)))
	mux.Handle("POST "+prefix+"/admin/ai/translate", guard.RequireRole(roleAdmin, http.HandlerFunc(h.Translate)))
	// Learner-facing AI coach (Phase 3): writing correction + level-limited chat.
	mux.Handle("POST "+prefix+"/ai/writing", guard.Require(http.HandlerFunc(h.Writing)))
	mux.Handle("POST "+prefix+"/ai/chat", guard.Require(http.HandlerFunc(h.Chat)))
	mux.Handle("GET "+prefix+"/ai/voice/config", guard.Require(http.HandlerFunc(h.VoiceConfig)))
	// Live voice relay: authenticated inside via single-use ws-ticket
	// (browsers cannot set Authorization on a WS handshake).
	mux.Handle("GET "+prefix+"/ai/voice/ws", http.HandlerFunc(h.VoiceWS))
	mux.Handle("POST "+prefix+"/admin/ai/test", guard.RequireRole(roleAdmin, http.HandlerFunc(h.AdminTest)))
	mux.Handle("GET "+prefix+"/admin/ai/usage", guard.RequireRole(roleAdmin, http.HandlerFunc(h.AdminUsage)))
}

func (h *Handler) Draft(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Topic      string `json:"topic"`
		Level      string `json:"level"`
		TargetLang string `json:"target_lang"`
		NativeLang string `json:"native_lang"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	d, provider, err := h.svc.Draft(r.Context(), domain.DraftInput{
		Topic: in.Topic, Level: in.Level, TargetLang: in.TargetLang, NativeLang: in.NativeLang,
	})
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"draft": d, "provider": provider})
}

func (h *Handler) Vocab(w http.ResponseWriter, r *http.Request) {
	var in struct {
		TargetLang string `json:"target_lang"`
		NativeLang string `json:"native_lang"`
		Level      string `json:"level"`
		Topic      string `json:"topic"`
		Count      int    `json:"count"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	items, provider, err := h.svc.DraftVocab(r.Context(), domain.VocabInput{
		TargetLang: in.TargetLang, NativeLang: in.NativeLang, Level: in.Level, Topic: in.Topic, Count: in.Count,
	})
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"items": items, "provider": provider})
}

func (h *Handler) Translate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text     string `json:"word"`
		FromLang string `json:"from_lang"`
		ToLang   string `json:"to_lang"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	out, provider, err := h.svc.Translate(r.Context(), domain.TranslateInput{Text: in.Text, FromLang: in.FromLang, ToLang: in.ToLang})
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"translation": out, "provider": provider})
}

func (h *Handler) Writing(w http.ResponseWriter, r *http.Request) {
	userID, tier, ok := h.caller(r)
	if !ok {
		web.Error(w, r, apperr.ErrInternal)
		return
	}
	res, ok := h.reserveQuota(w, r, userID, tier, domain.FeatureWriting)
	if !ok {
		return
	}
	var in struct {
		Text       string `json:"text"`
		TargetLang string `json:"target_lang"`
		NativeLang string `json:"native_lang"`
		Level      string `json:"level"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		res.Release()
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	fb, provider, usage, err := h.svc.WritingFeedback(r.Context(), domain.WritingInput{
		Text: in.Text, TargetLang: in.TargetLang, NativeLang: in.NativeLang, Level: in.Level,
	})
	settleOrRelease(r, res, provider, usage, err)
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"feedback": fb, "provider": provider})
}

func (h *Handler) Chat(w http.ResponseWriter, r *http.Request) {
	userID, tier, ok := h.caller(r)
	if !ok {
		web.Error(w, r, apperr.ErrInternal)
		return
	}
	res, ok := h.reserveQuota(w, r, userID, tier, domain.FeatureChat)
	if !ok {
		return
	}
	var in struct {
		Messages   []domain.ChatMessage `json:"messages"`
		TargetLang string               `json:"target_lang"`
		NativeLang string               `json:"native_lang"`
		Level      string               `json:"level"`
		Scenario   *domain.ChatScenario `json:"scenario"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		res.Release()
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	rep, provider, usage, err := h.svc.Chat(r.Context(), domain.ChatInput{
		Messages: in.Messages, TargetLang: in.TargetLang, NativeLang: in.NativeLang, Level: in.Level, Scenario: in.Scenario,
	})
	settleOrRelease(r, res, provider, usage, err)
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"reply": rep, "provider": provider})
}

// VoiceConfig returns live voice settings and remaining voice minutes.
func (h *Handler) VoiceConfig(w http.ResponseWriter, r *http.Request) {
	userID, tier, ok := h.caller(r)
	if !ok {
		web.Error(w, r, apperr.ErrInternal)
		return
	}
	web.JSON(w, http.StatusOK, h.svc.VoiceConfig(r.Context(), userID, tier))
}

// AdminUsage returns usage totals per feature over the last N days
// (default 30) for the admin panel.
func (h *Handler) AdminUsage(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	if days <= 0 {
		days = 30
	}
	totals, err := h.svc.UsageByFeature(r.Context(), days)
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"days": days, "features": totals})
}

// AdminTest probes the provider configured for one AI feature
// (chat|writing|pron) and reports ok/provider/model/latency/error so an
// admin can verify key, model and connection from the panel.
func (h *Handler) AdminTest(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Feature string `json:"feature"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	res, err := h.svc.TestProvider(r.Context(), in.Feature)
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, res)
}
