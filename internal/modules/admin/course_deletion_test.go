package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/leksuu/platform/internal/modules/course/domain"
	"github.com/leksuu/platform/internal/modules/course/repo"
	mediastore "github.com/leksuu/platform/internal/modules/media/store"
)

func TestCourseDeletionRoutesRequireAdmin(t *testing.T) {
	for _, role := range []string{"", "learner", "teacher", "admin"} {
		t.Run(role, func(t *testing.T) {
			ctx := context.Background()
			r := repo.NewMemoryCourseRepo()
			store, err := mediastore.NewLocal(t.TempDir(), "https://owned.test")
			if err != nil {
				t.Fatal(err)
			}
			course := &domain.Course{Language: "en", CEFR: "A1", Title: "Delete test"}
			if err := r.CreateCourse(ctx, course); err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			New(Deps{Repo: r, Store: store, Guard: testGuard{role}}).Mount(mux, "/api/v1")
			for _, endpoint := range []struct{ method, path, body string }{
				{"GET", "/api/v1/admin/course-deletions", ""},
				{"POST", "/api/v1/admin/course-deletions/" + course.ID + "/retry", ""},
				{"DELETE", "/api/v1/admin/courses/" + course.ID, `{"title":"Delete test"}`},
			} {
				out := httptest.NewRecorder()
				mux.ServeHTTP(out, httptest.NewRequest(endpoint.method, endpoint.path, strings.NewReader(endpoint.body)))
				want := http.StatusForbidden
				if role == "admin" {
					want = http.StatusOK
					if endpoint.method == http.MethodDelete {
						want = http.StatusAccepted
					}
				}
				if out.Code != want {
					t.Fatalf("%s %s: got %d want %d: %s", role, endpoint.path, out.Code, want, out.Body.String())
				}
			}
			_, err = r.Course(ctx, course.ID)
			if role != "admin" && err != nil {
				t.Fatal("unauthorized request deleted course")
			}
		})
	}
}
