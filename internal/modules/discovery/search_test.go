package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/authn"
)

type fakeSource struct {
	rows    map[string]map[string]any
	version string
	fail    bool
}

func (s *fakeSource) LibrarySnapshot(ctx context.Context, known []byte, visit func(string, string, string, []byte)) error {
	if s.fail {
		return errors.New("offline")
	}
	var versions map[string]string
	json.Unmarshal(known, &versions)
	for kind, p := range s.rows {
		var raw []byte
		if versions[kind] != s.version {
			raw, _ = json.Marshal(p)
		}
		visit(kind, kind, s.version, raw)
	}
	return nil
}

func fixture() *fakeSource {
	s := &fakeSource{rows: map[string]map[string]any{}, version: "1"}
	for kind, title := range map[string]string{"music": "Morning Tide", "story": "Morning Tide at Sea", "video": "La Mer (The Sea)", "podcast": "Studio Notes"} {
		p := map[string]any{
			"title": title, "language": "en", "published": true, "media_kind": kind,
			"level": "B1", "level_verified": kind == "music", "rights_approved": true, "rights_reference": "fixture",
			"hls_manifest_key": "hls/test/master.m3u8", "translation_status": map[string]string{"fa": "approved", "ckb": "approved"},
			"transcript": []any{map[string]any{"cue_id": "one", "start": 0, "end": 3, "timing_status": "approved", "exercise_review": "approved",
				"text":        map[string]string{"music": "We walked beside the water", "story": "The ship reached the lighthouse", "video": "Watch the shoreline", "podcast": "Our microphone is live"}[kind],
				"translation": map[string]string{"fa": "کتاب‌های کوچک", "ckb": "ڕۆژێکی خۆش"}, "translation_review": map[string]string{"fa": "approved", "ckb": "approved"}, "editorial_review": map[string]string{"decision": "approved"}}},
		}
		if kind != "music" {
			p["transcript"].([]any)[0].(map[string]any)["translation"] = map[string]string{"fa": "الف", "ckb": "ب"}
		}
		s.rows[kind] = p
	}
	s.rows["music"]["artist"] = "Ray Ellis"
	s.rows["story"]["review"] = map[string]any{"quality_review": "approved", "rights_approved": true, "audio_transcript_match_verified": true}
	s.rows["story"]["genre"] = []string{"Adventure", "Travel"}
	s.rows["story"]["author"] = "Mary North"
	s.rows["story"]["description"] = "A journey to the coast"
	s.rows["podcast"]["series_name"] = "Sound Journal"
	return s
}

func TestRelevance(t *testing.T) {
	idx := New(fixture())
	for _, tc := range []struct{ q, want string }{
		{"Morning Tide", "music"}, {"MORNIN", "music"}, {"morning   -- tide", "music"}, {"Tide Ray Ellis", "music"},
		{"Ray Ellis", "music"}, {"ray elils", "music"}, {"beside the water", "music"}, {"كِتـاب هاي", "music"},
		{"ڕۆژێکی", "music"}, {"at sea", "story"}, {"lighthouse", "story"}, {"mary north", "story"}, {"travel", "story"}, {"journey", "story"},
		{"la mer", "video"}, {"the sea", "video"}, {"shoreline", "video"}, {"studio notes", "podcast"}, {"microphone", "podcast"}, {"sound journal", "podcast"},
	} {
		p, e := idx.Search(t.Context(), Query{Text: tc.q, Limit: 4}, false, "en")
		if e != nil || len(p.Items) == 0 || p.Items[0].Kind != tc.want {
			t.Errorf("%q got %+v", tc.q, p)
		}
	}
	if key("ڕڵۆێە") == key("رلویا") {
		t.Fatal("lost distinct letters")
	}
}

func TestFiltersAndInvalidation(t *testing.T) {
	s := fixture()
	idx := New(s)
	check := func(q Query, admin bool, lang string, want int) Page {
		t.Helper()
		q.Limit = 1
		page, e := idx.Search(t.Context(), q, admin, lang)
		if e != nil || page.Total != want {
			t.Fatalf("%+v => %v %v", q, page, e)
		}
		return page
	}
	first := check(Query{}, false, "en", 4)
	second := check(Query{Offset: 1}, false, "en", 4)
	if len(first.Items) != 1 || first.Items[0].ID == second.Items[0].ID || first.Items[0].Published != nil || first.Items[0].Status != nil {
		t.Fatal("paging or projection")
	}
	check(Query{Level: "B1"}, false, "en", 1)
	check(Query{Kind: "video"}, false, "en", 1)
	check(Query{Creator: "Mary", Genre: "Adventure"}, false, "en", 1)
	check(Query{Text: "%_'[]"}, false, "en", 0)
	check(Query{}, false, "de", 0)
	s.version = "2"
	s.rows["music"]["published"] = false
	s.rows["story"]["review"].(map[string]any)["rights_approved"] = false
	s.rows["video"]["rights_approved"] = false
	s.rows["podcast"]["translation_status"] = map[string]string{"fa": "draft", "ckb": "approved"}
	check(Query{}, false, "en", 0)
	check(Query{State: "draft"}, true, "", 1)
	check(Query{State: "pending"}, true, "", 4)
	check(Query{State: "published"}, true, "", 3)
	check(Query{State: "unpublished", Text: "Ray"}, true, "", 1)
	check(Query{Translation: "draft"}, true, "", 1)
	delete(s.rows, "music")
	check(Query{}, true, "", 3)
	s.fail = true
	if _, e := idx.Search(t.Context(), Query{}, true, ""); e == nil {
		t.Fatal("served stale data")
	}
}

type gates struct{}

func (gates) Require(h http.Handler) http.Handler { return h }
func (gates) RequireRole(role string, h http.Handler) http.Handler {
	if role != "admin" {
		panic(role)
	}
	return h
}
func (gates) RequirePremium(_ context.Context, id string) error {
	if id == "free" {
		return apperr.New("billing.premium_required", apperr.KindForbidden)
	}
	return nil
}
func TestRoutes(t *testing.T) {
	mux := http.NewServeMux()
	New(fixture()).Mount(mux, "", gates{}, gates{}, func(context.Context, string) (string, error) { return "en", nil })
	for _, tc := range []struct {
		role, url string
		status    int
	}{
		{"learner", "/admin/search", 403}, {"admin", "/admin/search?type=music", 200}, {"free", "/search", 403}, {"teacher", "/search", 403},
		{"learner", "/search?state=draft", 400}, {"learner", "/search?limit=999", 400}, {"learner", "/search?offset=-1", 400}, {"learner", "/search?q=sea", 200},
	} {
		req := httptest.NewRequest("GET", tc.url, nil)
		req = req.WithContext(authn.NewContext(req.Context(), authn.Principal{Subject: tc.role, Roles: []string{tc.role}}))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != tc.status || strings.Contains(w.Body.String(), "rights_reference") {
			t.Errorf("%+v: %d", tc, w.Code)
		}
	}
}

func TestAdditionalMetadataAndStaffIDs(t *testing.T) {
	s := fixture()
	s.rows["music"]["album"] = "Glass Gardens"
	s.rows["story"]["category"] = "Poetry"
	s.rows["story"]["tags"] = []string{"Mountains", "کوهستان"}
	s.rows["video"]["cast"] = []any{map[string]string{"name": "Sam Jones", "notes": "private-xyz"}}
	s.rows["video"]["director"] = "Pia Morgan"
	s.rows["video"]["original_title"] = "Bleu profond"
	s.rows["podcast"]["host"] = "Mara Casey"
	s.rows["podcast"]["podcast_title"] = "First Take"
	s.rows["podcast"]["episode_title"] = "The Long Walk"
	s.rows["podcast"]["category"] = "History"
	idx := New(s)
	for term, kind := range map[string]string{"glass gard": "music", "poetry": "story", "كُوهستـان": "story", "Sam Jones": "video", "pia MORGAN": "video", "bleu prof": "video", "Mara": "podcast", "first take": "podcast", "long walk": "podcast", "history": "podcast", "private-xyz": ""} {
		page, err := idx.Search(t.Context(), Query{Text: term, Limit: 12}, false, "en")
		if err != nil || kind == "" && page.Total != 0 || kind != "" && (page.Total != 1 || page.Items[0].Kind != kind) {
			t.Errorf("%q => %+v %v", term, page, err)
		}
	}
	const item = "3fb33a1d-d66e-4246-bfea-8a4e51d1619c"
	for _, admin := range []bool{false, true} {
		idx = New(idSource{fixture()})
		for _, term := range []string{item, strings.ToUpper(item[:8])} {
			page, e := idx.Search(t.Context(), Query{Text: term, Limit: 12}, admin, "en")
			if e != nil || admin && (page.Total != 1 || page.Items[0].ID != item) || !admin && page.Total != 0 {
				t.Errorf("admin=%v term=%q %+v", admin, term, page)
			}
		}
	}
}

type idSource struct{ *fakeSource }

func (s idSource) LibrarySnapshot(ctx context.Context, known []byte, visit func(string, string, string, []byte)) error {
	raw, _ := json.Marshal(s.rows["music"])
	visit("3fb33a1d-d66e-4246-bfea-8a4e51d1619c", "music", "1", raw)
	return nil
}
