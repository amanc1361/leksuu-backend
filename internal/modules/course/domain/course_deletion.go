package domain

import (
	"encoding/json"
	"strings"
)

// CourseDeletion survives database deletion and storage outages. Keys use the
// store's logical namespace; a cleanup retry never needs the deleted content.
type CourseDeletion struct {
	CourseID  string   `json:"course_id"`
	Title     string   `json:"title"`
	Keys      []string `json:"-"`
	Remaining int      `json:"remaining"`
}

// StorageReferences walks nested content, including imported dialogue/exercises.
// Only URL values and explicitly named object keys are candidates. resolve must
// reject URLs outside the configured store and unsafe logical keys.
func StorageReferences(raw json.RawMessage, resolve func(string, bool) string) []string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil
	}
	seen := map[string]bool{}
	var walk func(any, string)
	walk = func(v any, field string) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				walk(child, field+"."+k)
			}
		case []any:
			for _, child := range v {
				walk(child, field)
			}
		case string:
			normalizedPath := strings.ToLower(strings.ReplaceAll(field, "_", ""))
			normalized := normalizedPath[strings.LastIndex(normalizedPath, ".")+1:]
			explicit := normalized == "mediakey" || normalized == "storagekey" || normalized == "audiokey" || normalized == "coverkey" || normalized == "hlsmanifestkey" || normalized == "sourcekey" || strings.HasSuffix(normalizedPath, ".coverasset.key")
			if key := resolve(v, explicit); key != "" {
				seen[key] = true
			}
		}
	}
	walk(value, "")
	out := make([]string, 0, len(seen))
	for key := range seen {
		out = append(out, key)
	}
	return out
}
