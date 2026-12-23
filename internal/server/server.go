// Package server is yggdrasil's HTTP API: the metadata package's lookups as
// JSON under /v1, answered with the server's keys and shared cache.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ratatosk-labs/yggdrasil/metadata"
)

// Server answers with these; TVDB is on while it has a key.
type Server struct {
	TMDB   *metadata.TMDB
	TVDB   *metadata.TVDB
	Scenes *metadata.SceneSource
	Cache  interface{ Ping(context.Context) error } // nil: not checked

	mu        sync.Mutex
	checked   metadata.Status // the last key check, kept for checkTTL
	checkedAt time.Time
}

// groupID is a TMDB episode group id, or "" for TMDB's own order.
var groupID = regexp.MustCompile(`^[0-9a-zA-Z]*$`)

var errBadGroup = errors.New("bad group")

// key checks are reused this long; failures shorter
const (
	checkTTL  = 5 * time.Minute
	failedTTL = time.Minute
)

func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	m.HandleFunc("GET /v1/status", s.status)
	m.HandleFunc("GET /health", s.health)

	m.HandleFunc("GET /v1/tmdb/series", query(s.TMDB.SearchSeries))
	m.HandleFunc("GET /v1/tmdb/series/{id}", withID(func(ctx context.Context, id int, r *http.Request) (any, error) {
		group := r.URL.Query().Get("group")
		if !groupID.MatchString(group) {
			return nil, errBadGroup
		}
		return s.TMDB.Series(ctx, id, group)
	}))
	m.HandleFunc("GET /v1/tmdb/series/{id}/groups", withID(func(ctx context.Context, id int, _ *http.Request) (any, error) {
		return s.TMDB.EpisodeGroups(ctx, id)
	}))
	m.HandleFunc("GET /v1/tmdb/tvdb/{id}", withID(func(ctx context.Context, id int, _ *http.Request) (any, error) {
		tmdbID, err := s.TMDB.FindByTvdb(ctx, id)
		return map[string]int{"tmdbId": tmdbID}, err
	}))
	m.HandleFunc("GET /v1/tmdb/movies", query(s.TMDB.SearchMovies))
	m.HandleFunc("GET /v1/tmdb/movies/{id}", withID(func(ctx context.Context, id int, _ *http.Request) (any, error) {
		return s.TMDB.Movie(ctx, id)
	}))

	m.HandleFunc("GET /v1/tvdb/series", query(s.TVDB.SearchSeries))
	m.HandleFunc("GET /v1/tvdb/series/{id}", withID(func(ctx context.Context, id int, _ *http.Request) (any, error) {
		return s.TVDB.Series(ctx, id)
	}))

	m.HandleFunc("GET /v1/xem/names", func(w http.ResponseWriter, r *http.Request) {
		names, err := s.Scenes.Names(r.Context())
		if err != nil && len(names) > 0 { // a partial list beats none
			slog.Warn("xem names", "err", err)
			err = nil
		}
		reply(w, names, err)
	})
	m.HandleFunc("GET /v1/xem/shows", func(w http.ResponseWriter, r *http.Request) {
		shows, err := s.Scenes.XemShows(r.Context())
		ids := make([]int, 0, len(shows))
		for id := range shows {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		reply(w, ids, err)
	})
	m.HandleFunc("GET /v1/xem/{id}/mappings", withID(func(ctx context.Context, id int, _ *http.Request) (any, error) {
		return s.Scenes.XemMappings(ctx, id)
	}))
	m.HandleFunc("GET /v1/xem/{id}/numbers", withID(func(ctx context.Context, id int, _ *http.Request) (any, error) {
		return s.Scenes.XemTvdbNumbers(ctx, id)
	}))
	return ratatoskOnly(m)
}

// ratatoskOnly keeps out casual scraping, not a determined client.
func ratatoskOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", cacheControl(r))
		if strings.HasPrefix(r.URL.Path, "/v1/") && !strings.HasPrefix(r.UserAgent(), "ratatosk/") {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "yggdrasil serves ratatosk only", http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

const (
	lookupCache   = "public, max-age=3600, s-maxage=21600"
	searchCache   = "public, max-age=600, s-maxage=3600"
	notFoundCache = "public, max-age=300, s-maxage=300"
)

func cacheControl(r *http.Request) string {
	switch {
	case !strings.HasPrefix(r.URL.Path, "/v1/") || r.URL.Path == "/v1/status":
		return "no-store"
	case r.URL.Query().Has("q"):
		return searchCache
	}
	return lookupCache
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	st := metadata.Status{TMDB: s.TMDB.On(), TVDB: s.TVDB.On()}
	if r.URL.Query().Get("check") != "" {
		st = s.check(r.Context(), st)
	}
	reply(w, st, nil)
}

func (s *Server) check(ctx context.Context, st metadata.Status) metadata.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.checked
	ttl := checkTTL
	if c.TMDBError != "" || c.TVDBError != "" || c.XEMError != "" {
		ttl = failedTTL
	}
	if time.Since(s.checkedAt) < ttl && c.TMDB == st.TMDB && c.TVDB == st.TVDB {
		return c
	}
	if st.TMDB {
		if err := s.TMDB.Check(ctx); err != nil {
			st.TMDBError = err.Error()
		}
	}
	if st.TVDB {
		if err := s.TVDB.Check(ctx); err != nil {
			st.TVDBError = err.Error()
		}
	}
	if err := s.Scenes.Check(ctx); err != nil {
		st.XEMError = err.Error()
	}
	s.checked, s.checkedAt = st, time.Now()
	return st
}

// health checks the upstreams, unlike /healthz, which must not restart the pod when they fail.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	st := s.check(r.Context(), metadata.Status{TMDB: s.TMDB.On(), TVDB: s.TVDB.On()})
	part := func(on bool, msg, none string) string {
		switch {
		case !on:
			return none
		case msg != "":
			return msg
		}
		return "ok"
	}
	h := map[string]string{
		"tmdb":  part(st.TMDB, st.TMDBError, "no key"),
		"tvdb":  part(st.TVDB, st.TVDBError, "off"),
		"xem":   part(true, st.XEMError, ""),
		"cache": "ok",
	}
	if s.Cache != nil {
		if err := s.Cache.Ping(r.Context()); err != nil {
			h["cache"] = err.Error()
		}
	}
	code := http.StatusOK
	h["status"] = "ok"
	for k, v := range h {
		if k != "status" && v != "ok" && !(k == "tvdb" && v == "off") {
			code, h["status"] = http.StatusServiceUnavailable, "failing"
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(h)
}

func query[T any](search func(context.Context, string) ([]T, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("q")
		if q == "" {
			http.Error(w, "q is required", http.StatusBadRequest)
			return
		}
		out, err := search(r.Context(), q)
		if out == nil {
			out = []T{}
		}
		reply(w, out, err)
	}
}

func withID(get func(ctx context.Context, id int, r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil || id <= 0 {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		v, err := get(r.Context(), id, r)
		reply(w, v, err)
	}
}

func reply(w http.ResponseWriter, v any, err error) {
	switch {
	case errors.Is(err, metadata.ErrNotFound):
		w.Header().Set("Cache-Control", notFoundCache)
		http.Error(w, "not found", http.StatusNotFound)
		return
	case errors.Is(err, errBadGroup):
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	case errors.Is(err, metadata.ErrNoKey):
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	case err != nil:
		slog.Warn("lookup failed", "err", err)
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "the metadata service failed", http.StatusBadGateway) // details stay in the log
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
