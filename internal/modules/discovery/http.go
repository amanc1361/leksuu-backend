package discovery

import (
	"context"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/leksuu/platform/internal/shared/apperr"
	"github.com/leksuu/platform/internal/shared/authn"
	"github.com/leksuu/platform/internal/shared/web"
)

type Guard interface {
	Require(http.Handler) http.Handler
	RequireRole(string, http.Handler) http.Handler
}
type Premium interface {
	RequirePremium(context.Context, string) error
}
type Target func(context.Context, string) (string, error)

func parse(r *http.Request, admin bool) (Query, bool) {
	v := r.URL.Query()
	for name, x := range v {
		if len(x) != 1 || !utf8.ValidString(x[0]) || utf8.RuneCountInString(x[0]) > 120 {
			return Query{}, false
		}
		switch name {
		case "q", "type", "level", "creator", "genre", "collection", "language", "sort", "limit", "offset":
		case "state", "translation":
			if !admin {
				return Query{}, false
			}
		default:
			return Query{}, false
		}
	}
	q := Query{Text: v.Get("q"), Kind: v.Get("type"), Level: v.Get("level"), Creator: v.Get("creator"), Genre: v.Get("genre"), Collection: v.Get("collection"), Language: v.Get("language"), State: v.Get("state"), Translation: v.Get("translation"), Sort: v.Get("sort"), Limit: 12}
	switch q.Kind {
	case "", "story", "music", "video", "podcast":
	default:
		return q, false
	}
	switch q.State {
	case "", "published", "unpublished", "draft", "pending":
	default:
		return q, false
	}
	switch q.Level {
	case "", "A1", "A2", "B1", "B2", "C1", "C2":
	default:
		return q, false
	}
	switch q.Sort {
	case "", "title", "relevance":
	default:
		return q, false
	}
	var err error
	if v.Has("offset") {
		q.Offset, err = strconv.Atoi(v.Get("offset"))
		if err != nil || q.Offset < 0 || q.Offset > 100000 {
			return q, false
		}
	}
	if v.Has("limit") {
		q.Limit, err = strconv.Atoi(v.Get("limit"))
		if err != nil || q.Limit < 1 || q.Limit > 50 {
			return q, false
		}
	}
	return q, true
}

func (idx *Index) Mount(mux *http.ServeMux, prefix string, guard Guard, premium Premium, target Target) {
	handler := func(admin bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
			defer cancel()
			p, ok := authn.FromContext(ctx)
			if !ok || p.Subject == "" || (admin && !p.HasRole("admin")) || (!admin && p.AccountType() != authn.AccountLearner) {
				web.Error(w, r, apperr.New("auth.forbidden", apperr.KindForbidden))
				return
			}
			q, ok := parse(r, admin)
			if !ok {
				web.Error(w, r, apperr.ErrBadRequest)
				return
			}
			lang := ""
			if !admin {
				if err := premium.RequirePremium(ctx, p.Subject); err != nil {
					web.Error(w, r, err)
					return
				}
				var err error
				lang, err = target(ctx, p.Subject)
				if err != nil {
					web.Error(w, r, err)
					return
				}
				if lang == "" {
					web.Error(w, r, apperr.ErrBadRequest)
					return
				}
			}
			page, err := idx.Search(ctx, q, admin, lang)
			if err != nil {
				web.Error(w, r, apperr.ErrInternal)
				return
			}
			web.JSON(w, http.StatusOK, page)
		}
	}
	mux.Handle("GET "+prefix+"/search", guard.Require(handler(false)))
	mux.Handle("GET "+prefix+"/admin/search", guard.RequireRole("admin", handler(true)))
}
