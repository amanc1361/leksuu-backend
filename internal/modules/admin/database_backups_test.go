package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	backupdomain "github.com/leksuu/platform/internal/modules/backup/domain"
	"github.com/leksuu/platform/internal/modules/backup/testutil"
	backupusecase "github.com/leksuu/platform/internal/modules/backup/usecase"
)

type fixtureDumper struct{}

func (fixtureDumper) Available() bool { return true }
func (fixtureDumper) Dump(_ context.Context, w io.Writer) error {
	_, err := io.WriteString(w, "PGDMP-private-data")
	return err
}

func TestDatabaseBackupsAdminOnlyAndPrivateDownloads(t *testing.T) {
	repo := testutil.NewRepository()
	svc := backupusecase.NewService(repo, fixtureDumper{}, t.TempDir(), time.Minute)
	defer svc.Close()
	mux := http.NewServeMux()
	New(Deps{Guard: testGuard{"admin"}, DatabaseBackups: svc}).Mount(mux, "/api/v1")
	created := httptest.NewRecorder()
	mux.ServeHTTP(created, httptest.NewRequest("POST", "/api/v1/admin/database-backups", nil))
	if created.Code != 202 {
		t.Fatal("backup creation failed", created.Code, created.Body.String())
	}
	var job backupdomain.Backup
	if err := json.Unmarshal(created.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ready, _ := repo.Get(context.Background(), job.ID)
		if ready.Status == backupdomain.Ready {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, role := range []string{"", "student", "teacher", "admin"} {
		routes := http.NewServeMux()
		New(Deps{Guard: testGuard{role}, DatabaseBackups: svc}).Mount(routes, "/api/v1")
		for _, endpoint := range []struct{ method, path string }{{"GET", "/api/v1/admin/database-backups"}, {"POST", "/api/v1/admin/database-backups"}, {"GET", "/api/v1/admin/database-backups/" + job.ID + "/download"}} {
			if role == "admin" && endpoint.method == "POST" {
				continue
			}
			out := httptest.NewRecorder()
			routes.ServeHTTP(out, httptest.NewRequest(endpoint.method, endpoint.path, nil))
			if role != "admin" {
				if out.Code != 403 || strings.Contains(out.Body.String(), "private-data") {
					t.Fatal("backup exposed to non-admin", role, out.Code)
				}
				continue
			}
			if out.Code != 200 {
				t.Fatal("admin route failed", endpoint.path, out.Code, out.Body.String())
			}
			if !strings.Contains(out.Header().Get("Cache-Control"), "no-store") {
				t.Fatal("private data can be cached")
			}
			if strings.HasSuffix(endpoint.path, "/download") {
				if out.Body.String() != "PGDMP-private-data" {
					t.Fatal("download bytes corrupted")
				}
				if !strings.HasPrefix(out.Header().Get("Content-Disposition"), "attachment;") {
					t.Fatal("download disposition missing")
				}
			}
		}
	}
	// Resume/range requests are authenticated through the same route.
	ranged := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/api/v1/admin/database-backups/"+job.ID+"/download", nil)
	request.Header.Set("Range", "bytes=0-4")
	mux.ServeHTTP(ranged, request)
	if ranged.Code != 206 || ranged.Body.String() != "PGDMP" {
		t.Fatal("range download failed", ranged.Code, ranged.Body.String())
	}
}
