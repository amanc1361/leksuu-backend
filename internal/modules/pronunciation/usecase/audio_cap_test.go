package usecase

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	aidomain "github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
)

// wavBytes builds a 16 kHz mono 16-bit PCM WAV of the given duration
// (32000 bytes/sec) with a correct header.
func wavBytes(seconds int) []byte {
	dataLen := seconds * 32000
	buf := make([]byte, 44+dataLen)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataLen))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], 16000)
	binary.LittleEndian.PutUint32(buf[28:32], 32000)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataLen))
	return buf
}

func TestCheckAudioCap(t *testing.T) {
	if err := CheckAudioCap(wavBytes(5)); err != nil {
		t.Fatalf("5s WAV must pass: %v", err)
	}
	if err := CheckAudioCap(wavBytes(30)); err != nil {
		t.Fatalf("30s WAV must pass: %v", err)
	}
	// 31s at 16kHz mono is under the byte cap but over the duration cap.
	if err := CheckAudioCap(wavBytes(31)); !errors.Is(err, ErrAudioTooLarge) {
		t.Fatalf("31s WAV: want audio_too_large, got %v", err)
	}
	if err := CheckAudioCap(make([]byte, domain.MaxAudioBytes+1)); !errors.Is(err, ErrAudioTooLarge) {
		t.Fatalf("over byte cap: want audio_too_large, got %v", err)
	}
	// Non-WAV under the byte cap passes (duration not parseable).
	if err := CheckAudioCap([]byte("webm-opus-bytes")); err != nil {
		t.Fatalf("small non-WAV must pass: %v", err)
	}
}

type countingScorer struct{ calls int }

func (c *countingScorer) Name() string { return "counting" }
func (c *countingScorer) Score(context.Context, domain.ScoreInput) (*domain.Assessment, aidomain.TokenUsage, error) {
	c.calls++
	return &domain.Assessment{Overall: 90}, aidomain.TokenUsage{}, nil
}

// Oversized audio is rejected before the provider is called.
func TestScoreRejectsOversizedAudioBeforeProvider(t *testing.T) {
	scorer := &countingScorer{}
	svc := NewService(scorer, nil, nil)
	_, _, _, err := svc.Score(context.Background(), "u", "", 0,
		domain.ScoreInput{Expected: "hello", Audio: wavBytes(45)})
	if !errors.Is(err, ErrAudioTooLarge) {
		t.Fatalf("want audio_too_large, got %v", err)
	}
	if scorer.calls != 0 {
		t.Fatalf("provider called %d times for oversized audio", scorer.calls)
	}
}
