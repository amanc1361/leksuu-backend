package discovery

import (
	"context"
	"sort"
	"strings"
	"unicode/utf8"
)

type Query struct {
	Text, Kind, Level, Creator, Genre, Collection, Language, State, Translation, Sort string
	Offset, Limit                                                                     int
}
type Page struct {
	Items  []Result `json:"items"`
	Total  int      `json:"total"`
	Offset int      `json:"offset"`
}

func (d *document) matches(q Query, admin bool, language string) bool {
	r := d.result
	if !admin && (!d.eligible || d.language != language || language == "") {
		return false
	}
	if q.Kind != "" && q.Kind != r.Kind || q.Level != "" && q.Level != r.Level || q.Language != "" && q.Language != r.Language {
		return false
	}
	for _, f := range [][2]string{{q.Creator, d.creator}, {q.Genre, r.Genre}, {q.Collection, r.Collection}} {
		if f[0] != "" && !strings.Contains(key(f[1]), key(f[0])) {
			return false
		}
	}
	if admin {
		draft := d.status["fa"] == "draft" || d.status["ckb"] == "draft"
		switch q.State {
		case "published":
			if !d.published {
				return false
			}
		case "unpublished":
			if d.published {
				return false
			}
		case "draft":
			if !draft {
				return false
			}
		case "pending":
			if d.eligible {
				return false
			}
		}
		if q.Translation != "" {
			if q.Translation == "missing" {
				return d.status["fa"] == "" || d.status["ckb"] == ""
			}
			return d.status["fa"] == q.Translation || d.status["ckb"] == q.Translation
		}
	}
	return true
}

// One insertion, deletion, substitution or adjacent transposition.
func near(a, b string) bool {
	x, y := []rune(a), []rune(b)
	if len(x) > len(y) {
		x, y = y, x
	}
	if len(x) < 4 || len(y)-len(x) > 1 {
		return false
	}
	for i := range x {
		if x[i] == y[i] {
			continue
		}
		if len(x) != len(y) {
			return string(x[i:]) == string(y[i+1:])
		}
		return string(x[i+1:]) == string(y[i+1:]) || i+1 < len(x) && x[i] == y[i+1] && x[i+1] == y[i] && string(x[i+2:]) == string(y[i+2:])
	}
	return true
}

func snippet(p passage, q string) string {
	const width = 96
	runes := []rune(p.raw)
	if len(runes) <= width {
		return p.raw
	}
	pos := strings.Index(p.normalized, q)
	start := 0
	if pos > 0 {
		remaining := utf8.RuneCountInString(p.normalized[:pos])
		for i, r := range runes {
			if remaining == 0 {
				start = max(0, i-24)
				break
			}
			if key(string(r)) != "" {
				remaining--
			}
		}
	}
	end := min(len(runes), start+width)
	s := string(runes[start:end])
	if start > 0 {
		s = "…" + s
	}
	if end < len(runes) {
		s += "…"
	}
	return s
}

func (d *document) score(q string) (int, string) {
	switch {
	case q == "":
		return 1, ""
	case d.title == q:
		return 100, ""
	case strings.HasPrefix(d.title, q):
		return 90, ""
	case d.creator == q:
		return 85, ""
	case strings.Contains(d.title, q):
		return 80, ""
	case strings.Contains(d.creator, q), strings.Contains(d.meta, q):
		return 70, ""
	case strings.Contains(d.title+d.creator, q), strings.Contains(d.creator+d.title, q):
		return 65, ""
	}
	for _, detail := range d.details {
		if strings.Contains(detail.normalized, q) {
			return 68, snippet(detail, q)
		}
	}
	switch {
	case strings.Contains(d.summary.normalized, q):
		return 60, snippet(d.summary, q)
	case near(d.title, q), near(d.creator, q):
		return 55, ""
	}
	if grams(q, func(h uint16) bool { return d.signature[h/64]&(1<<(h%64)) != 0 }) {
		for _, line := range d.lines {
			if strings.Contains(line.normalized, q) {
				return 40, snippet(line, q)
			}
		}
	}
	return 0, ""
}
func (idx *Index) Search(ctx context.Context, q Query, admin bool, language string) (Page, error) {
	page := Page{Items: []Result{}, Offset: q.Offset}
	term := key(q.Text)
	if term == "" && strings.TrimSpace(q.Text) != "" {
		return page, nil
	}
	docs, err := idx.snapshot(ctx)
	if err != nil {
		return page, err
	}
	type hit struct {
		d       *document
		score   int
		excerpt string
	}
	hits := []hit{}
	for _, d := range docs {
		if ctx.Err() != nil {
			return page, ctx.Err()
		}
		if !d.matches(q, admin, language) {
			continue
		}
		score, s := d.score(term)
		// IDs are for staff lookup only. Keep partial ID matches specific enough
		// that common single words do not match short hexadecimal prefixes.
		if admin && term != "" {
			id := key(d.result.ID)
			if term == id {
				score, s = 110, ""
			} else if len(term) >= 8 && strings.HasPrefix(id, term) {
				score, s = 105, ""
			}
		}
		if score > 0 {
			hits = append(hits, hit{d, score, s})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if q.Sort != "title" && a.score != b.score {
			return a.score > b.score
		}
		if a.d.title != b.d.title {
			return a.d.title < b.d.title
		}
		return a.d.result.ID < b.d.result.ID
	})
	page.Total = len(hits)
	for _, h := range hits[min(page.Total, q.Offset):min(page.Total, q.Offset+q.Limit)] {
		r := h.d.result
		r.Excerpt = h.excerpt
		if r.Excerpt == "" && r.Kind == "story" {
			r.Excerpt = snippet(h.d.summary, "")
		}
		if admin {
			r.Published = &h.d.published
			r.Status = h.d.status
			r.Pending = !h.d.eligible
		}
		page.Items = append(page.Items, r)
	}
	return page, nil
}
