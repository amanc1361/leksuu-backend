package usecase

import (
	"encoding/binary"

	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
)

// ErrAudioTooLarge is returned when a recording exceeds the server-side
// size/duration cap. The frontend should ask for a shorter recording.
var ErrAudioTooLarge = apperr.New("pronunciation.audio_too_large", apperr.KindValidation)

// CheckAudioCap rejects recordings over the byte cap, and WAV recordings
// over the duration cap, before quota reservation or any provider call.
// Non-WAV audio (e.g. webm/opus) has no cheap header duration, so only the
// byte cap applies to it; the frontend sends WAV for the LLM/Azure scorers.
func CheckAudioCap(audio []byte) error {
	if len(audio) > domain.MaxAudioBytes {
		return ErrAudioTooLarge
	}
	if secs, ok := wavDurationSeconds(audio); ok && secs > domain.MaxAudioSeconds {
		return ErrAudioTooLarge
	}
	return nil
}

// wavDurationSeconds parses a RIFF/WAVE header (fmt + data chunks) and
// returns dataBytes/byteRate. ok=false when the audio is not a parseable
// WAV (other formats, truncated header, zero byte rate).
func wavDurationSeconds(audio []byte) (float64, bool) {
	if len(audio) < 44 || string(audio[0:4]) != "RIFF" || string(audio[8:12]) != "WAVE" {
		return 0, false
	}
	var byteRate uint32
	var dataBytes uint32
	for off := 12; off+8 <= len(audio); {
		id := string(audio[off : off+4])
		size := binary.LittleEndian.Uint32(audio[off+4 : off+8])
		body := off + 8
		switch id {
		case "fmt ":
			if size >= 12 && body+12 <= len(audio) {
				byteRate = binary.LittleEndian.Uint32(audio[body+8 : body+12])
			}
		case "data":
			dataBytes = size
			// A data chunk claiming more than the buffer holds is
			// truncated/lying; trust the actual remaining bytes.
			if rem := uint32(len(audio) - body); dataBytes > rem {
				dataBytes = rem
			}
		}
		if byteRate > 0 && dataBytes > 0 {
			return float64(dataBytes) / float64(byteRate), true
		}
		// Chunks are word-aligned: odd sizes carry one pad byte.
		next := body + int(size)
		if size%2 == 1 {
			next++
		}
		if next <= off {
			return 0, false
		}
		off = next
	}
	return 0, false
}
