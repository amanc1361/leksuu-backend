package web

import (
	"net/http"
	"strconv"

	"github.com/leksuu/platform/internal/shared/paging"
)

// Page bounds re-exported for handlers; see shared/paging.
const (
	DefaultPageLimit = paging.DefaultLimit
	MaxPageLimit     = paging.MaxLimit
)

// PageParams reads ?limit=&offset= from a request, clamped to
// [1, MaxPageLimit] and offset >= 0. Missing or invalid values fall back
// to the default page.
func PageParams(r *http.Request) (limit, offset int) {
	q := r.URL.Query()
	limit, _ = strconv.Atoi(q.Get("limit"))
	offset, _ = strconv.Atoi(q.Get("offset"))
	return paging.Normalize(limit, offset)
}

// NormalizePage clamps a limit/offset pair to the same bounds PageParams
// applies.
func NormalizePage(limit, offset int) (int, int) { return paging.Normalize(limit, offset) }

// SlicePage returns the [offset, offset+limit) window of items.
func SlicePage[T any](items []T, limit, offset int) []T { return paging.Slice(items, limit, offset) }
