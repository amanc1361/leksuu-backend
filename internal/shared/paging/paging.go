// Package paging holds the shared bounds for formerly unbounded list
// endpoints, so handlers, services and repositories clamp identically.
package paging

// The default page is deliberately large (500) so existing clients that
// expect the whole list keep working until a list genuinely outgrows one
// page; ?limit= and ?offset= then page through the rest without any
// response-shape change.
const (
	DefaultLimit = 500
	MaxLimit     = 500
)

// Normalize clamps a limit/offset pair to [1, MaxLimit] and offset >= 0.
// A non-positive limit means "the default page", never "unbounded".
func Normalize(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// Slice returns the [offset, offset+limit) window of items (already in its
// final order), for in-memory repositories mirroring SQL LIMIT/OFFSET.
// The result is never nil, so JSON renders [] rather than null.
func Slice[T any](items []T, limit, offset int) []T {
	limit, offset = Normalize(limit, offset)
	if offset >= len(items) {
		return []T{}
	}
	end := offset + limit
	if end > len(items) {
		end = len(items)
	}
	return append([]T{}, items[offset:end]...)
}
