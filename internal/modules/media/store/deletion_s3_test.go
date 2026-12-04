//go:build s3

package store

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestS3DeletionStaysInsideConfiguredPrefix(t *testing.T) {
	var removed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			removed = append(removed, r.URL.Path)
			w.WriteHeader(204)
			return
		}
		if got := r.URL.Query().Get("prefix"); got != "leksuu/hls/item/version/" {
			t.Errorf("unsafe list prefix %q", got)
		}
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>bucket</Name><IsTruncated>false</IsTruncated><Contents><Key>leksuu/hls/item/version/master.m3u8</Key><Size>1</Size></Contents><Contents><Key>leksuu/hls/item/version/v360/seg.ts</Key><Size>1</Size></Contents><Contents><Key>leksuu/hls/item/version-other/keep.ts</Key><Size>1</Size></Contents></ListBucketResult>`)
	}))
	defer srv.Close()
	store, err := NewS3(strings.TrimPrefix(srv.URL, "http://"), "us-east-1", "bucket", "leksuu", "key", "secret", "https://cdn.test", false, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.KeyFromReference("https://cdn.test/leksuu/audio.mp3", false); got != "audio.mp3" {
		t.Fatal("wrong public key", got)
	}
	if got := store.KeyFromReference("https://cdn.test/other-app/audio.mp3", false); got != "" {
		t.Fatal("accepted foreign prefix", got)
	}
	keys, err := store.List(context.Background(), "hls/item/version/")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 {
		t.Fatalf("listed sibling prefix: %v", keys)
	}
	for _, key := range keys {
		if err := store.Remove(context.Background(), key); err != nil {
			t.Fatal(err)
		}
	}
	if len(removed) != 2 || removed[0] != "/bucket/leksuu/hls/item/version/master.m3u8" || removed[1] != "/bucket/leksuu/hls/item/version/v360/seg.ts" {
		t.Fatalf("wrong deletion paths: %v", removed)
	}
}
