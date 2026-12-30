// Package providererr carries upstream AI-provider failures (HTTP status and
// a truncated, secret-free response snippet) so callers can log and surface
// them for admin diagnostics instead of a generic error.
package providererr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// Error is an upstream provider failure. Status is 0 for transport or
// malformed-response failures. Snippet is a truncated provider response
// body with any configured secret already redacted by the caller.
type Error struct {
	Status  int
	Snippet string
	Err     error
}

func (e *Error) Error() string {
	switch {
	case e.Status > 0 && e.Snippet != "":
		return fmt.Sprintf("provider status %d: %s", e.Status, e.Snippet)
	case e.Status > 0:
		return fmt.Sprintf("provider status %d", e.Status)
	case e.Err != nil:
		return e.Err.Error()
	default:
		return "provider error"
	}
}

func (e *Error) Unwrap() error { return e.Err }

// HTTP builds an Error from a non-2xx provider response.
func HTTP(status int, body []byte, secrets ...string) *Error {
	return &Error{Status: status, Snippet: Snippet(body, secrets...)}
}

// Wrap annotates a transport/parse failure (no HTTP status).
func Wrap(err error) error {
	if err == nil {
		return nil
	}
	var pe *Error
	if errors.As(err, &pe) {
		return err
	}
	return &Error{Err: err}
}

// Status extracts the upstream HTTP status from err, or 0.
func Status(err error) int {
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Status
	}
	return 0
}

// Snippet truncates a provider response body for logs/admin display:
// whitespace collapsed, secrets redacted, at most 300 runes.
func Snippet(body []byte, secrets ...string) string {
	s := strings.Join(strings.Fields(string(body)), " ")
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "***")
		}
	}
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}

// Log records one provider failure as a structured warning. It never logs
// API keys or user content — only feature, provider, model, status, error.
func Log(ctx context.Context, feature, provider, model string, err error) {
	if err == nil {
		return
	}
	attrs := []any{
		"feature", feature,
		"provider", provider,
		"model", model,
		"error", err.Error(),
	}
	if status := Status(err); status > 0 {
		attrs = append(attrs, "http_status", status)
	}
	slog.WarnContext(ctx, "ai provider failure", attrs...)
}
