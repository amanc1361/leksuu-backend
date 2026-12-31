package pronunciation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
)

const azureFixture = `{
  "RecognitionStatus": "Success",
  "DisplayText": "I go to school.",
  "NBest": [{
    "Display": "I go to school.",
    "PronunciationAssessment": {
      "AccuracyScore": 82.4, "FluencyScore": 90.0,
      "CompletenessScore": 100.0, "ProsodyScore": 77.6, "PronScore": 84.2
    },
    "Words": [
      {"Word": "I", "PronunciationAssessment": {"AccuracyScore": 95.0, "ErrorType": "None"}},
      {"Word": "go", "PronunciationAssessment": {"AccuracyScore": 88.5, "ErrorType": "None"}},
      {"Word": "to", "PronunciationAssessment": {"AccuracyScore": 60.2, "ErrorType": "Mispronunciation"}},
      {"Word": "school", "PronunciationAssessment": {"AccuracyScore": 91.0, "ErrorType": "None"}}
    ]
  }]
}`

func TestParseAzureAssessment(t *testing.T) {
	a, err := parseAzureAssessment([]byte(azureFixture))
	if err != nil {
		t.Fatal(err)
	}
	if a.Overall != 84 || a.Transcript != "I go to school." {
		t.Fatalf("unexpected assessment: %+v", a)
	}
	if a.Accuracy == nil || *a.Accuracy != 82 || a.Fluency == nil || *a.Fluency != 90 ||
		a.Prosody == nil || *a.Prosody != 78 {
		t.Fatalf("unexpected dimension scores: %+v", a)
	}
	if len(a.Words) != 4 || a.Words[2].Word != "to" || a.Words[2].Score != 60 {
		t.Fatalf("unexpected word scores: %+v", a.Words)
	}
	if _, err := parseAzureAssessment([]byte(`{"RecognitionStatus":"NoMatch","NBest":[]}`)); err == nil {
		t.Fatal("empty NBest must error, not score zero")
	}
}

func TestAzureScorerRequest(t *testing.T) {
	var gotKey, gotCT, gotLang string
	var gotCfg map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("Ocp-Apim-Subscription-Key")
		gotCT = r.Header.Get("Content-Type")
		gotLang = r.URL.Query().Get("language")
		raw, _ := base64.StdEncoding.DecodeString(r.Header.Get("Pronunciation-Assessment"))
		_ = json.Unmarshal(raw, &gotCfg)
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(azureFixture))
	}))
	defer server.Close()

	scorer := azureScorer{key: "k", region: "westeurope", englishAccent: "en-GB", client: server.Client(), endpoint: server.URL}
	a, _, err := scorer.Score(context.Background(), domain.ScoreInput{
		Expected: "I go to school", Lang: "en", Audio: []byte{1, 2, 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.Overall != 84 {
		t.Fatalf("overall = %d, want 84", a.Overall)
	}
	if gotKey != "k" || !strings.Contains(gotCT, "audio/wav") || gotLang != "en-GB" {
		t.Fatalf("bad request: key=%q ct=%q lang=%q", gotKey, gotCT, gotLang)
	}
	if gotCfg["ReferenceText"] != "I go to school" || gotCfg["GradingSystem"] != "HundredMark" ||
		gotCfg["Granularity"] != "Word" || gotCfg["EnableMiscue"] != true {
		t.Fatalf("bad assessment config: %+v", gotCfg)
	}
	// Locale mapping for the other target languages.
	for lang, want := range map[string]string{"de": "de-DE", "fr": "fr-FR", "tr": "tr-TR", "en": "en-GB"} {
		if got := scorer.azureLocale(lang); got != want {
			t.Fatalf("locale(%s) = %s, want %s", lang, got, want)
		}
	}
}
