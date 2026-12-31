package usecase

import (
	"context"
	"encoding/binary"
	"strings"

	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
)

// ProbePronunciation runs the currently configured scorer against a short
// silent WAV so an admin can verify key/model/connection from the panel.
// Returns provider and model (model empty for azure/http/stub).
func (s *Service) ProbePronunciation(ctx context.Context) (string, string, error) {
	scorer := s.resolveScorer(ctx)
	if scorer == nil {
		return "", "", ErrScoringUnavailable
	}
	provider, model := scorer.Name(), ""
	if i := strings.Index(provider, ":"); i >= 0 {
		provider, model = provider[:i], provider[i+1:]
	}
	if !scorerAvailable(scorer) {
		return provider, model, ErrScoringUnavailable
	}
	_, _, err := scorer.Score(ctx, domain.ScoreInput{
		Expected: "hello", Lang: "en", Audio: SilentWAV(), ContentType: "audio/wav",
	})
	return provider, model, err
}

// SilentWAV returns 0.5s of 16 kHz mono 16-bit PCM silence as a WAV file.
func SilentWAV() []byte {
	const sampleRate = 16000
	const samples = sampleRate / 2
	dataLen := samples * 2
	buf := make([]byte, 44+dataLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataLen))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16) // fmt chunk size
	binary.LittleEndian.PutUint16(buf[20:22], 1)  // PCM
	binary.LittleEndian.PutUint16(buf[22:24], 1)  // mono
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], sampleRate*2) // byte rate
	binary.LittleEndian.PutUint16(buf[32:34], 2)            // block align
	binary.LittleEndian.PutUint16(buf[34:36], 16)           // bits per sample
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataLen))
	return buf
}
