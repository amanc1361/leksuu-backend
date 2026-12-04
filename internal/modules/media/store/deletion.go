package store

import (
	"context"
	"io/fs"
	"net/url"
	"path"
	"path/filepath"
	"strings"
)

func referenceKey(value, base string, explicit bool) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if strings.Contains(value, "://") || strings.HasPrefix(value, "/") {
		u, err := url.Parse(value)
		if err != nil {
			return ""
		}
		b, err := url.Parse(strings.TrimRight(base, "/") + "/")
		if err != nil {
			return ""
		}
		// Absolute URLs must have exactly the configured origin and base path.
		if (u.IsAbs() || u.Host != "") && (u.Scheme != b.Scheme || u.Host != b.Host || u.User != nil) {
			return ""
		}
		if !strings.HasPrefix(u.Path, b.Path) {
			return ""
		}
		value = strings.TrimPrefix(u.Path, b.Path)
	} else if !explicit {
		return ""
	}
	if value == "" || strings.ContainsAny(value, "\\?#\x00") || strings.HasPrefix(value, "/") || path.Clean(value) != value || value == "." || strings.HasPrefix(value, "../") {
		return ""
	}
	return value
}

func (l *Local) KeyFromReference(value string, explicit bool) string {
	return referenceKey(value, l.baseURL+"/media", explicit)
}

func (l *Local) List(ctx context.Context, prefix string) ([]string, error) {
	if referenceKey(strings.TrimSuffix(prefix, "/"), "", true) == "" {
		return nil, fs.ErrInvalid
	}
	var keys []string
	err := filepath.WalkDir(l.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(l.dir, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
		return nil
	})
	return keys, err
}
