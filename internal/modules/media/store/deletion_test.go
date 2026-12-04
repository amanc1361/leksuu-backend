package store

import "testing"

func TestOwnedReferenceKey(t *testing.T) {
	for _, tc := range []struct {
		value    string
		explicit bool
		want     string
	}{
		{"https://cdn.test/media/audio/a.mp3?playback=token", false, "audio/a.mp3"},
		{"/media/audio/a.mp3", false, "audio/a.mp3"},
		{"audio/a.mp3", true, "audio/a.mp3"},
		{"a word", false, ""},
		{"../outside", true, ""},
		{"audio/../outside", true, ""},
		{"https://evil.test/media/audio/a.mp3", false, ""},
		{"//evil.test/media/audio/a.mp3", false, ""},
		{"https://cdn.test/media/../outside", false, ""},
		{"https://cdn.test/media/%2e%2e/outside", false, ""},
		{"https://cdn.test/mediax/audio/a.mp3", false, ""},
	} {
		if got := referenceKey(tc.value, "https://cdn.test/media", tc.explicit); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.value, got, tc.want)
		}
	}
}
