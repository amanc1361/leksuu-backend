package pronunciation

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"

	aidomain "github.com/leksuu/platform/internal/modules/ai/domain"
	"github.com/leksuu/platform/internal/modules/pronunciation/domain"
	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/providererr"
)

// azureScorer calls Azure AI Speech Pronunciation Assessment (REST).
// Azure expects WAV PCM 16 kHz mono audio; other formats (e.g. the webm/opus
// MediaRecorder produces) are rejected by Azure and surface as a provider
// error — the frontend must send WAV for this provider.
type azureScorer struct {
	key           string
	region        string
	englishAccent string // "en-US" | "en-GB"
	client        *http.Client
	// endpoint overrides the Azure host in tests.
	endpoint string
}

func (p azureScorer) Name() string { return "azure" }

// azureLocale maps a target language to the Azure assessment locale.
func (p azureScorer) azureLocale(lang string) string {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "de":
		return "de-DE"
	case "fr":
		return "fr-FR"
	case "tr":
		return "tr-TR"
	default: // en and anything unknown
		if p.englishAccent == "en-GB" {
			return "en-GB"
		}
		return "en-US"
	}
}

func (p azureScorer) Score(ctx context.Context, in domain.ScoreInput) (*domain.Assessment, aidomain.TokenUsage, error) {
	a, err := p.score(ctx, in)
	if err != nil {
		providererr.Log(ctx, "pron", "azure", p.region, err)
	}
	// Azure bills per audio hour, not tokens: no token usage to report,
	// the ledger keeps the flat per-score estimate.
	return a, aidomain.TokenUsage{}, err
}

func (p azureScorer) score(ctx context.Context, in domain.ScoreInput) (*domain.Assessment, error) {
	if p.key == "" || p.region == "" {
		return nil, apperr.New("pronunciation.unavailable", apperr.KindConflict)
	}
	host := p.endpoint
	if host == "" {
		host = "https://" + p.region + ".stt.speech.microsoft.com"
	}
	u := host + "/speech/recognition/conversation/cognitiveservices/v1?language=" +
		url.QueryEscape(p.azureLocale(in.Lang)) + "&format=detailed"
	assessmentCfg, _ := json.Marshal(map[string]any{
		"ReferenceText":           in.Expected,
		"GradingSystem":           "HundredMark",
		"Granularity":             "Word",
		"Dimension":               "Comprehensive",
		"EnableMiscue":            true,
		"EnableProsodyAssessment": true,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(in.Audio))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Ocp-Apim-Subscription-Key", p.key)
	req.Header.Set("Content-Type", "audio/wav; codecs=audio/pcm; samplerate=16000")
	req.Header.Set("Pronunciation-Assessment", base64.StdEncoding.EncodeToString(assessmentCfg))
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, providererr.Wrap(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, providererr.HTTP(resp.StatusCode, data, p.key)
	}
	return parseAzureAssessment(data)
}

// azureResponse mirrors the Azure detailed recognition result.
type azureResponse struct {
	RecognitionStatus string `json:"RecognitionStatus"`
	DisplayText       string `json:"DisplayText"`
	NBest             []struct {
		Display                 string `json:"Display"`
		PronunciationAssessment struct {
			AccuracyScore     float64 `json:"AccuracyScore"`
			FluencyScore      float64 `json:"FluencyScore"`
			CompletenessScore float64 `json:"CompletenessScore"`
			ProsodyScore      float64 `json:"ProsodyScore"`
			PronScore         float64 `json:"PronScore"`
		} `json:"PronunciationAssessment"`
		Words []struct {
			Word                    string `json:"Word"`
			PronunciationAssessment struct {
				AccuracyScore float64 `json:"AccuracyScore"`
				ErrorType     string  `json:"ErrorType"`
			} `json:"PronunciationAssessment"`
		} `json:"Words"`
	} `json:"NBest"`
}

func roundScore(f float64) int {
	n := int(math.Round(f))
	if n < 0 {
		return 0
	}
	if n > 100 {
		return 100
	}
	return n
}

// parseAzureAssessment maps an Azure response into the domain Assessment.
func parseAzureAssessment(data []byte) (*domain.Assessment, error) {
	var r azureResponse
	if err := json.Unmarshal(data, &r); err != nil || len(r.NBest) == 0 {
		return nil, apperr.New("pronunciation.bad_output", apperr.KindValidation)
	}
	best := r.NBest[0]
	pa := best.PronunciationAssessment
	overall := pa.PronScore
	if overall == 0 {
		overall = pa.AccuracyScore
	}
	accuracy := roundScore(pa.AccuracyScore)
	fluency := roundScore(pa.FluencyScore)
	a := &domain.Assessment{
		Overall:    roundScore(overall),
		Transcript: best.Display,
		Accuracy:   &accuracy,
		Fluency:    &fluency,
	}
	if a.Transcript == "" {
		a.Transcript = r.DisplayText
	}
	if pa.ProsodyScore > 0 {
		prosody := roundScore(pa.ProsodyScore)
		a.Prosody = &prosody
	}
	for _, w := range best.Words {
		a.Words = append(a.Words, domain.WordScore{
			Word:  w.Word,
			Score: roundScore(w.PronunciationAssessment.AccuracyScore),
		})
	}
	if a.Words == nil {
		a.Words = []domain.WordScore{}
	}
	return a, nil
}
