package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPageParams(t *testing.T) {
	cases := []struct {
		url        string
		limit, off int
	}{
		{"/x", DefaultPageLimit, 0},
		{"/x?limit=10&offset=20", 10, 20},
		{"/x?limit=100000", MaxPageLimit, 0},
		{"/x?limit=0&offset=-5", DefaultPageLimit, 0},
		{"/x?limit=abc&offset=xyz", DefaultPageLimit, 0},
		{"/x?limit=1", 1, 0},
	}
	for _, c := range cases {
		limit, off := PageParams(httptest.NewRequest(http.MethodGet, c.url, nil))
		if limit != c.limit || off != c.off {
			t.Fatalf("%s: got (%d,%d), want (%d,%d)", c.url, limit, off, c.limit, c.off)
		}
	}
}

func TestSlicePage(t *testing.T) {
	items := []int{1, 2, 3, 4, 5}
	if got := SlicePage(items, 2, 1); len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Fatalf("window = %v", got)
	}
	if got := SlicePage(items, 2, 99); got == nil || len(got) != 0 {
		t.Fatalf("past-end page = %v, want empty non-nil", got)
	}
	if got := SlicePage(items, 0, 0); len(got) != 5 {
		t.Fatalf("default page = %v", got)
	}
}
