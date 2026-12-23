package usecase

import (
	"encoding/json"
	"path"
	"reflect"
	"strings"

	"github.com/leksuu/platform/internal/shared/apperr"
)

func acceptedMediaReview(value string) bool {
	return value == "approved" || value == "auto_approved"
}

var ErrMediaPublicationReview = apperr.New("admin.media_publication_review_required", apperr.KindConflict)

// PublicationBlockers describes the saved draft at the moment the server refuses publication.
type PublicationBlockers map[string][]int

func (b PublicationBlockers) Error() string     { return ErrMediaPublicationReview.Error() }
func (b PublicationBlockers) Unwrap() error     { return ErrMediaPublicationReview }
func (b PublicationBlockers) ErrorDetails() any { return b }

// publicationAllowed is deliberately conservative for imported stories with
// review metadata. A generated draft or incomplete timing never satisfies it.
func publicationAllowed(payload json.RawMessage, requireSorani bool) bool {
	var item struct {
		Review struct {
			RightsApproved               bool   `json:"rights_approved"`
			QualityReview                string `json:"quality_review"`
			AudioTranscriptMatchVerified bool   `json:"audio_transcript_match_verified"`
		} `json:"review"`
		TranslationStatus map[string]string `json:"translation_status"`
		Transcript        []struct {
			Start           *float64 `json:"start"`
			End             *float64 `json:"end"`
			TimingStatus    string   `json:"timing_status"`
			EditorialReview struct {
				Decision string `json:"decision"`
			} `json:"editorial_review"`
		} `json:"transcript"`
	}
	if json.Unmarshal(payload, &item) != nil || !item.Review.RightsApproved ||
		!acceptedMediaReview(item.Review.QualityReview) || !item.Review.AudioTranscriptMatchVerified ||
		!acceptedMediaReview(item.TranslationStatus["fa"]) || (requireSorani && !acceptedMediaReview(item.TranslationStatus["ckb"])) ||
		len(item.Transcript) == 0 {
		return false
	}
	for _, cue := range item.Transcript {
		if cue.Start != nil && cue.End != nil && *cue.Start >= 0 && *cue.End > *cue.Start {
			continue
		}
		if cue.TimingStatus != "not_in_audio" || cue.EditorialReview.Decision != "not_in_audio" {
			return false
		}
	}
	return true
}

func guardImportedMutation(existing, replacement json.RawMessage) error {
	var before, after map[string]any
	if json.Unmarshal(existing, &before) != nil || json.Unmarshal(replacement, &after) != nil {
		return apperr.ErrBadRequest
	}
	if before["source_id"] == nil {
		return guardPublication(existing, replacement)
	}
	for _, key := range []string{"source_id", "source_url", "audio_sha256", "url", "transcript", "translation_status", "review"} {
		if !reflect.DeepEqual(before[key], after[key]) {
			return ErrStoryTimingConflict
		}
	}
	return guardPublication(existing, replacement)
}

func guardPublication(existing, replacement json.RawMessage) error {
	var before, after struct {
		Published       bool            `json:"published"`
		Review          json.RawMessage `json:"review"`
		MediaKind       string          `json:"media_kind"`
		RightsApproved  bool            `json:"rights_approved"`
		RightsReference string          `json:"rights_reference"`
		HLSManifestKey  string          `json:"hls_manifest_key"`
		Transcript      []struct {
			CueID           string   `json:"cue_id"`
			Start           *float64 `json:"start"`
			End             *float64 `json:"end"`
			TimingStatus    string   `json:"timing_status"`
			EditorialReview struct {
				Decision string `json:"decision"`
			} `json:"editorial_review"`
			Translation       map[string]string `json:"translation"`
			TranslationReview map[string]string `json:"translation_review"`
			ExerciseReview    string            `json:"exercise_review"`
		} `json:"transcript"`
	}
	if json.Unmarshal(existing, &before) != nil || json.Unmarshal(replacement, &after) != nil {
		return apperr.ErrBadRequest
	}
	if before.Published && after.Published && (before.MediaKind == "music" || before.MediaKind == "video" || before.MediaKind == "podcast") {
		var oldFields, newFields map[string]any
		if json.Unmarshal(existing, &oldFields) != nil || json.Unmarshal(replacement, &newFields) != nil {
			return apperr.ErrBadRequest
		}
		for _, key := range []string{"url", "transcript", "rights_approved", "rights_reference", "hls_manifest_key", "translation_status", "review"} {
			if !reflect.DeepEqual(oldFields[key], newFields[key]) {
				return ErrMediaPublicationReview
			}
		}
	}
	requireSorani := true
	if before.MediaKind == "video" || before.MediaKind == "music" {
		requireSorani = false
		for _, cue := range before.Transcript {
			if strings.TrimSpace(cue.Translation["ckb"]) != "" {
				requireSorani = true
				break
			}
		}
	}
	if before.Published || !after.Published {
		return nil
	}
	blockers := PublicationBlockers{}
	if before.MediaKind == "music" || before.MediaKind == "video" || before.MediaKind == "podcast" {
		if !before.RightsApproved {
			blockers["rights"] = []int{}
		}
		if strings.TrimSpace(before.RightsReference) == "" {
			blockers["reference"] = []int{}
		}
		if len(before.Transcript) == 0 {
			blockers["transcript"] = []int{}
		}
		if before.MediaKind != "podcast" && (!strings.HasPrefix(before.HLSManifestKey, "hls/") || path.Base(before.HLSManifestKey) != "master.m3u8") {
			blockers["hls"] = []int{}
		}
		for index, cue := range before.Transcript {
			add := func(reason string) { blockers[reason] = append(blockers[reason], index+1) }
			if cue.CueID == "" {
				add("cueId")
			}
			if cue.Start == nil || cue.End == nil || *cue.Start < 0 || *cue.End <= *cue.Start {
				add("timing")
			} else if !acceptedMediaReview(cue.TimingStatus) || !acceptedMediaReview(cue.EditorialReview.Decision) {
				add("sourceReview")
			}
			for _, lang := range []string{"fa", "ckb"} {
				if lang == "ckb" && !requireSorani {
					continue
				}
				if strings.TrimSpace(cue.Translation[lang]) == "" {
					add(lang + "Missing")
				} else if !acceptedMediaReview(cue.TranslationReview[lang]) {
					add(lang + "Review")
				}
			}
			if before.MediaKind != "podcast" && !acceptedMediaReview(cue.ExerciseReview) {
				add("exercise")
			}
		}
	}
	if len(before.Review) > 0 && string(before.Review) != "null" && !publicationAllowed(existing, requireSorani) {
		blockers["publicationReview"] = []int{}
	}
	if len(blockers) > 0 {
		return blockers
	}
	return nil
}

// SearchEligible re-evaluates today's publication gate, even for legacy
// publications. Never change the stored publication flag.
func SearchEligible(kind string, payload json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(payload, &fields) != nil || string(fields["published"]) != "true" {
		return false
	}
	if kind == "story" {
		return publicationAllowed(payload, true)
	}
	if string(fields["media_kind"]) != `"`+kind+`"` {
		return false
	}
	fields["published"] = json.RawMessage("false")
	draft, err := json.Marshal(fields)
	return err == nil && guardPublication(draft, payload) == nil
}
