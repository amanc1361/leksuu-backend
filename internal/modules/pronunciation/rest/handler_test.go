package rest

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	aidomain "github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/usecase"
	"github.com/leksuu/platform/internal/shared/authn"
)

type countingQuota struct{ reserves int }

func (q *countingQuota) ReserveQuota(context.Context, string, string, string, string, int) (aidomain.Reservation, error) {
	q.reserves++
	return aidomain.NoopReservation{}, nil
}

// Oversized audio is rejected with the clear error code before quota is
// reserved (and therefore before any provider call).
func TestScoreOversizedAudioRejectedBeforeQuota(t *testing.T) {
	quota := &countingQuota{}
	h := NewHandler(usecase.NewService(nil, nil, nil), nil, quota)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("expected", "hello")
	fw, _ := mw.CreateFormFile("audio", "audio.wav")
	_, _ = fw.Write(make([]byte, domain.MaxAudioBytes+1))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/pronunciation/score", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req = req.WithContext(authn.NewContext(req.Context(), authn.Principal{Subject: "u1", Roles: []string{"student"}}))
	rec := httptest.NewRecorder()
	h.Score(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "pronunciation.audio_too_large") {
		t.Fatalf("want audio_too_large code, body %s", rec.Body.String())
	}
	if quota.reserves != 0 {
		t.Fatalf("quota reserved %d times for oversized audio", quota.reserves)
	}
}
