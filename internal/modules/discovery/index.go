// Package discovery indexes only the media library. Course videos have a
// separate authorization model and are never candidates for these routes.
package discovery

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"

	admin "github.com/leksuu/platform/internal/modules/admin/usecase"
	"golang.org/x/text/unicode/norm"
)

type Source interface {
	LibrarySnapshot(context.Context, []byte, func(string, string, string, []byte)) error
}

type Index struct {
	source   Source
	lock     chan struct{}
	versions map[string]string
	docs     map[string]*document
	expires  time.Time
}

func New(s Source) *Index { return &Index{source: s, lock: make(chan struct{}, 1)} }

// Reuse immutable documents only while the DB confirms their versions.
// Do not serve stale hits on failure. Expire before transaction ID wraparound.
func (idx *Index) snapshot(ctx context.Context) (map[string]*document, error) {
	select {
	case idx.lock <- struct{}{}:
		defer func() { <-idx.lock }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	cold := time.Now().After(idx.expires)
	known := []byte("{}")
	if !cold {
		known, _ = json.Marshal(idx.versions)
	}
	docs := map[string]*document{}
	versions := map[string]string{}
	err := idx.source.LibrarySnapshot(ctx, known, func(id, kind, v string, raw []byte) {
		d := idx.docs[id]
		if raw != nil {
			d = build(id, kind, raw)
		}
		if d == nil {
			d = &document{result: Result{ID: id, Kind: kind}}
		}
		docs[id] = d
		versions[id] = v
	})
	if err != nil {
		return nil, err
	}
	idx.docs, idx.versions = docs, versions
	if cold {
		idx.expires = time.Now().Add(time.Hour)
	}
	return docs, nil
}

// Compact keys handle spacing, punctuation and ZWNJ without folding letters
// like ڕ, ڵ, ێ, ۆ and ە. Source strings are retained for display.
func key(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case 'ي':
			return 'ی'
		case 'ك':
			return 'ک'
		case 'ـ':
			return -1
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, norm.NFC.String(s))
}

type Result struct {
	ID         string            `json:"id"`
	Kind       string            `json:"kind"`
	Title      string            `json:"title"`
	Creator    string            `json:"creator,omitempty"`
	Image      string            `json:"image,omitempty"`
	Genre      string            `json:"genre,omitempty"`
	Collection string            `json:"collection,omitempty"`
	Language   string            `json:"language,omitempty"`
	Level      string            `json:"level,omitempty"`
	Duration   float64           `json:"duration,omitempty"`
	Excerpt    string            `json:"excerpt,omitempty"`
	Published  *bool             `json:"published,omitempty"`
	Status     map[string]string `json:"translation_status,omitempty"`
	Pending    bool              `json:"pending,omitempty"`
}
type passage struct{ raw, normalized string }
type document struct {
	result                         Result
	title, creator, meta, language string
	published, eligible            bool
	status                         map[string]string
	summary                        passage
	details                        []passage
	lines                          []passage
	// A lossy trigram signature skips unrelated transcripts. Every candidate
	// is rechecked against its actual normalized text before being returned.
	signature [1024]uint64
}

func grams(s string, visit func(uint16) bool) bool {
	var a, b uint32
	n := 0
	for _, r := range s {
		if n >= 2 && !visit(uint16((a*16777619^b*65599^uint32(r)*31337)>>8)) {
			return false
		}
		a, b = b, uint32(r)
		n++
	}
	return true
}
func (d *document) add(s string) {
	k := key(s)
	if k == "" {
		return
	}
	d.lines = append(d.lines, passage{s, k})
	grams(k, func(h uint16) bool { d.signature[h/64] |= 1 << (h % 64); return true })
}

func approved(s string) bool { return s == "approved" || s == "auto_approved" }

// Only accept display names, never index arbitrary JSON (IDs, notes or URLs).
func displayNames(raw json.RawMessage) []string {
	var values []json.RawMessage
	if json.Unmarshal(raw, &values) != nil {
		values = []json.RawMessage{raw}
	}
	names := []string{}
	for _, v := range values {
		var name string
		if json.Unmarshal(v, &name) != nil {
			var person struct{ Name string }
			if json.Unmarshal(v, &person) != nil {
				continue
			}
			name = person.Name
		}
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func build(id, kind string, raw []byte) *document {
	var p struct {
		Genre, Album, Category, Tags, Director, Cast, Host, Guests json.RawMessage
		OriginalTitle                                              json.RawMessage `json:"original_title"`
		AlternativeTitles                                          json.RawMessage `json:"alternative_titles"`
		EpisodeTitle                                               json.RawMessage `json:"episode_title"`
		PodcastTitle                                               json.RawMessage `json:"podcast_title"`
		Summary, Synopsis                                          json.RawMessage
		SeriesName                                                 string `json:"series_name"`
		SeriesID                                                   string `json:"series_id"`
		Creator                                                    string
		Title, Artist, Author                                      string
		Language, Cover, Poster, Level                             string
		Description, Collection                                    string
		CollectionName                                             string `json:"collection_name"`
		CollectionDescription                                      string `json:"collection_description"`
		AudioLanguage                                              string `json:"audio_language"`
		Verified                                                   bool   `json:"level_verified"`
		Review                                                     struct {
			Verified bool `json:"cefr_verified"`
		}
		Duration   float64 `json:"media_duration_seconds"`
		Published  bool
		Status     map[string]string `json:"translation_status"`
		Transcript []struct {
			Text        string
			Translation map[string]string
		}
	}
	if json.Unmarshal(raw, &p) != nil {
		return nil
	}
	genre := strings.Join(displayNames(p.Genre), ", ")
	r := Result{ID: id, Kind: kind, Title: p.Title, Creator: p.Artist, Image: p.Cover, Language: p.Language, Genre: genre, Collection: p.CollectionName}
	if r.Collection == "" {
		r.Collection = p.Collection
	}
	if kind == "story" {
		r.Creator = p.Author
	}
	if kind == "podcast" {
		if p.SeriesName != "" {
			r.Collection = p.SeriesName
		}
		if r.Collection == "" {
			r.Collection = p.SeriesID
		}
	}
	var extra []json.RawMessage
	switch kind {
	case "music":
		extra = []json.RawMessage{p.Album}
	case "story":
		extra = []json.RawMessage{p.Category, p.Tags, p.Summary}
	case "video":
		extra = []json.RawMessage{p.OriginalTitle, p.AlternativeTitles, p.Director, p.Cast, p.Synopsis}
		if r.Creator == "" {
			r.Creator = strings.Join(displayNames(p.Director), ", ")
		}
	case "podcast":
		extra = []json.RawMessage{p.PodcastTitle, p.EpisodeTitle, p.Host, p.Guests, p.Category, p.Summary}
		if r.Creator == "" {
			r.Creator = strings.Join(displayNames(p.Host), ", ")
		}
		if r.Title == "" {
			r.Title = strings.Join(displayNames(p.EpisodeTitle), " ")
		}
		if p.SeriesName == "" && len(displayNames(p.PodcastTitle)) > 0 {
			r.Collection = strings.Join(displayNames(p.PodcastTitle), ", ")
		}
	}
	if r.Creator == "" {
		r.Creator = p.Creator
	}
	if kind == "video" && p.Poster != "" {
		r.Image = p.Poster
	}
	if kind == "podcast" {
		r.Duration = p.Duration
	}
	if p.AudioLanguage != "" {
		r.Language = p.AudioLanguage
	}
	if p.Verified || (kind == "story" && p.Review.Verified) {
		switch p.Level {
		case "A1", "A2", "B1", "B2", "C1", "C2":
			r.Level = p.Level
		}
	}
	d := &document{result: r, title: key(r.Title), creator: key(r.Creator), language: p.Language, published: p.Published, status: p.Status,
		meta:    strings.Join([]string{key(genre), key(r.Collection), key(p.Creator), key(p.Collection), key(p.CollectionName), key(p.Author), key(p.Artist), key(r.Language)}, " "),
		summary: passage{p.Description, key(p.Description)}}
	for _, field := range extra {
		for _, name := range displayNames(field) {
			d.details = append(d.details, passage{name, key(name)})
		}
	}
	d.add(p.CollectionDescription)
	for _, c := range p.Transcript {
		d.add(c.Text)
		d.add(c.Translation["fa"])
		d.add(c.Translation["ckb"])
	}
	d.eligible = r.Title != "" && approved(p.Status["fa"]) && admin.SearchEligible(kind, raw)
	for _, v := range p.Status {
		if !approved(v) {
			d.eligible = false
		}
	}
	return d
}
