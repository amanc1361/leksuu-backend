// Package domain describes private, complete PostgreSQL database archives.
package domain

import (
	"encoding/hex"
	"strings"
	"time"

	"github.com/leksuu/platform/internal/shared/apperr"
)

const (
	Running = "running"
	Ready   = "ready"
	Failed  = "failed"
)

type Backup struct {
	ID          string     `json:"id"`
	Filename    string     `json:"filename"`
	Status      string     `json:"status"`
	Bytes       int64      `json:"bytes"`
	SHA256      string     `json:"sha256,omitempty"`
	ErrorCode   string     `json:"error_code,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

var (
	ErrBusy        = apperr.New("backup.busy", apperr.KindConflict)
	ErrNotFound    = apperr.New("backup.not_found", apperr.KindNotFound)
	ErrNotReady    = apperr.New("backup.not_ready", apperr.KindConflict)
	ErrUnavailable = apperr.New("backup.unavailable", apperr.KindInternal)
)

func ValidID(value string) bool {
	if len(value) != 32 && len(value) != 36 {
		return false
	}
	if len(value) == 36 && (value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-') {
		return false
	}
	raw, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	return err == nil && len(raw) == 16
}
