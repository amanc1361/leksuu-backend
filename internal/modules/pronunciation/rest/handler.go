// Package rest exposes pronunciation scoring for shadowing recordings.
// Authenticated learners POST an audio recording + the expected phrase.
package rest

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	aidomain "github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/usecase"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/authn"
	"github.com/leksuu/platform/internal/shared/web"
)

type Handler struct {
	svc     *usecase.Service
	premium Premium // optional; decides cap tier only
	quota   Quota   // optional; per-user AI caps + usage ledger
}

func NewHandler(svc *usecase.Service, premium Premium, quota Quota) *Handler {
	return &Handler{svc: svc, premium: premium, quota: quota}
}

// tier resolves the caller's cap tier ("free" | "premium" | "pro").
func (h *Handler) tier(r *http.Request, pr authn.Principal) string {
	if pr.HasRole("admin") {
		return "pro"
	}
	if h.premium == nil {
		return "premium"
	}
	if err := h.premium.RequirePremium(r.Context(), pr.Subject); err == nil {
		return "premium"
	}
	return "free"
}

// multipartSlack bounds form overhead (expected/lang/line fields and
// boundaries) on top of the audio cap when limiting the request body.
const multipartSlack = 256 << 10

func (h *Handler) Score(w http.ResponseWriter, r *http.Request) {
	pr, ok := authn.FromContext(r.Context())
	if !ok {
		web.Error(w, r, apperr.ErrInternal)
		return
	}
	// Read and size-check the recording BEFORE reserving quota, so an
	// oversized upload neither consumes a cap unit nor reaches a provider.
	r.Body = http.MaxBytesReader(w, r.Body, domain.MaxAudioBytes+multipartSlack)
	if err := r.ParseMultipartForm(domain.MaxAudioBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			web.Error(w, r, usecase.ErrAudioTooLarge)
			return
		}
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	file, hdr, err := r.FormFile("audio")
	if err != nil {
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, domain.MaxAudioBytes+1))
	if err != nil {
		web.Error(w, r, apperr.ErrBadRequest)
		return
	}
	if err := usecase.CheckAudioCap(data); err != nil {
		web.Error(w, r, err)
		return
	}
	var res aidomain.Reservation
	if h.quota != nil {
		var err error
		res, err = h.quota.ReserveQuota(r.Context(), pr.Subject, h.tier(r, pr), "pron", "", 1)
		if err != nil {
			web.Error(w, r, err)
			return
		}
	}
	line, _ := strconv.Atoi(r.FormValue("line"))
	a, ls, usage, err := h.svc.Score(r.Context(), pr.Subject, r.FormValue("item_id"), line, domain.ScoreInput{
		Expected:    r.FormValue("expected"),
		Lang:        r.FormValue("lang"),
		Audio:       data,
		ContentType: hdr.Header.Get("Content-Type"),
	})
	provider := h.svc.ProviderName(r.Context())
	if res != nil {
		if err != nil && !usage.Reported {
			res.Release()
		} else {
			prov, model := provider, ""
			if i := strings.Index(provider, ":"); i >= 0 {
				prov, model = provider[:i], provider[i+1:]
			}
			res.Settle(r.Context(), prov, model, usage)
		}
	}
	if err != nil {
		if errors.Is(err, usecase.ErrScoringUnavailable) {
			web.JSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "pronunciation.unavailable", "message": "Pronunciation assessment is not configured."}})
			return
		}
		web.Error(w, r, err)
		return
	}
	resp := map[string]any{"assessment": a, "provider": provider}
	if ls != nil {
		resp["line_score"] = ls
	}
	web.JSON(w, http.StatusOK, resp)
}

func (h *Handler) Capabilities(w http.ResponseWriter, r *http.Request) {
	web.JSON(w, http.StatusOK, map[string]any{"available": h.svc.Available(r.Context()), "provider": h.svc.ProviderName(r.Context())})
}

func (h *Handler) Scores(w http.ResponseWriter, r *http.Request) {
	pr, ok := authn.FromContext(r.Context())
	if !ok {
		web.Error(w, r, apperr.ErrInternal)
		return
	}
	scores, err := h.svc.Scores(r.Context(), pr.Subject, r.URL.Query().Get("item_id"))
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, map[string]any{"scores": scores})
}

func (h *Handler) Summary(w http.ResponseWriter, r *http.Request) {
	pr, ok := authn.FromContext(r.Context())
	if !ok {
		web.Error(w, r, apperr.ErrInternal)
		return
	}
	sum, err := h.svc.Summary(r.Context(), pr.Subject)
	if err != nil {
		web.Error(w, r, err)
		return
	}
	web.JSON(w, http.StatusOK, sum)
}
