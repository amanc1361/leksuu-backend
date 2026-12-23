//go:build pgx

package discovery_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/leksuu/platform/internal/modules/course/repo"
	"github.com/leksuu/platform/internal/modules/discovery"
)

// Explicit opt-in. This test never seeds or changes the target database.
func TestLibraryReadOnly(t *testing.T) {
	url := os.Getenv("SEARCH_READ_ONLY_URL")
	if url == "" {
		t.Skip("no read-only integration target")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal("invalid configuration")
	}
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "8000"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("pool unavailable")
	}
	defer pool.Close()
	idx := discovery.New(repo.NewPostgresCourseRepo(pool))
	var count int
	if err := pool.QueryRow(ctx, `select count(*) from lesson_items i join lessons l on l.id=i.lesson_id join courses c on c.id=l.course_id where c.title='__media_library__' and i.kind in ('video','podcast','music','story')`).Scan(&count); err != nil {
		t.Fatal("count failed")
	}
	for _, q := range []string{"", "My Everything", "Ariana Grande", "عواقب عشقه", "book", "the", ""} {
		for _, admin := range []bool{true, false} {
			start := time.Now()
			page, e := idx.Search(ctx, discovery.Query{Text: q, Limit: 12}, admin, "en")
			if e != nil {
				t.Fatalf("read-only search failed (%T)", e)
			}
			if admin && q == "" && page.Total != count {
				t.Fatal("collection incomplete")
			}
			t.Logf("admin=%v q=%q total=%d elapsed=%v", admin, q, page.Total, time.Since(start))
			for _, r := range page.Items {
				if !admin && (r.Published != nil || r.Status != nil || r.ID == "3fb33a1d-d66e-4246-bfea-8a4e51d1619c") {
					t.Fatal("public disclosure")
				}
			}
		}
	}
	german, e := idx.Search(ctx, discovery.Query{Limit: 12}, false, "de")
	if e != nil {
		t.Fatal("language query failed")
	}
	t.Logf("German learner total=%d", german.Total)
}
