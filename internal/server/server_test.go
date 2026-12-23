package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ratatosk-labs/yggdrasil/metadata"
)

const show = `{"id":1396,"name":"The Series","original_name":"Serie","original_language":"ja","first_air_date":"2008-01-20",
"status":"Ended","seasons":[{"season_number":1}],"external_ids":{"tvdb_id":81189}}`

const seasons = `{"id":1396,"season/1":{"episodes":[{"id":62085,"season_number":1,"episode_number":1,"name":"Pilot","air_date":"2008-01-20"}]}}`

// checks counts TMDB key checks.
var checks int

// upstream fakes TMDB and XEM; TheTVDB has no key, so it is never asked.
func upstream(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tmdb/tv/1396":
			if strings.Contains(r.URL.Query().Get("append_to_response"), "season/") {
				w.Write([]byte(seasons))
			} else {
				w.Write([]byte(show))
			}
		case "/tmdb/search/tv":
			w.Write([]byte(`{"results":[` + show + `]}`))
		case "/tmdb/find/81189":
			w.Write([]byte(`{"tv_results":[{"id":1396}]}`))
		case "/tmdb/find/1":
			w.Write([]byte(`{"tv_results":[]}`))
		case "/tmdb/configuration":
			checks++
			w.Write([]byte(`{}`))
		case "/xem/allNames":
			w.Write([]byte(`{"result":"success","data":{"195721":[{"Shinryaku!? Ika Musume":2}]}}`))
		case "/xem/havemap":
			w.Write([]byte(`{"result":"success","data":["70668"]}`))
		default:
			t.Logf("upstream: no %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
}

// The client asks the server, which asks the services with its own keys:
// ratatosk gets the same answers as from the services themselves.
func TestRemote(t *testing.T) {
	up := upstream(t)
	defer up.Close()
	srv := &Server{
		TMDB:   metadata.NewTMDB(up.Client(), nil, "test", func() string { return "k" }, up.URL+"/tmdb/"),
		TVDB:   metadata.NewTVDB(up.Client(), nil, "test", func() (string, string) { return "", "" }, up.URL+"/tvdb/"),
		Scenes: metadata.NewSceneSource(up.Client(), nil, "test", up.URL+"/xem/"),
	}
	ygg := httptest.NewServer(srv.Handler())
	defer ygg.Close()
	r := metadata.NewRemote(ygg.Client(), nil, "ratatosk/test", ygg.URL)
	ctx := context.Background()

	s, err := r.TMDB().Series(ctx, 1396, "")
	if err != nil || s.Title != "The Series" || s.TvdbID != 81189 || len(s.Episodes) != 1 || s.Episodes[0].TmdbID != 62085 {
		t.Fatalf("series %+v %v", s, err)
	}
	if ss, err := r.TMDB().SearchSeries(ctx, "The Series"); err != nil || len(ss) != 1 || ss[0].TmdbID != 1396 {
		t.Errorf("search %+v %v", ss, err)
	}
	if id, err := r.TMDB().FindByTvdb(ctx, 81189); err != nil || id != 1396 {
		t.Errorf("find %d %v", id, err)
	}
	if _, err := r.TMDB().FindByTvdb(ctx, 1); !errors.Is(err, metadata.ErrNotFound) {
		t.Errorf("find unknown: %v", err)
	}
	if _, err := r.TMDB().Movie(ctx, 2); !errors.Is(err, metadata.ErrNotFound) {
		t.Errorf("unknown movie: %v", err)
	}
	if err := r.TMDB().Check(ctx); err != nil {
		t.Errorf("tmdb check: %v", err)
	}
	// one call for both; the server tries its keys at most every checkTTL
	if st, err := r.Status(ctx); err != nil || !st.TMDB || st.TVDB || st.TMDBError != "" || checks != 1 {
		t.Errorf("status %+v %v, %d checks", st, err, checks)
	}

	// TheTVDB without a key: off, and its lookups say so
	if r.TVDB().On() {
		t.Error("tvdb on without a key")
	}
	if err := r.TVDB().Check(ctx); !errors.Is(err, metadata.ErrNoKey) {
		t.Errorf("tvdb check: %v", err)
	}

	names, err := r.Scenes().Names(ctx)
	if err != nil || len(names) != 1 || names[0].TvdbID != 195721 || *names[0].SceneSeason != 2 || names[0].Type != "XemService" {
		t.Errorf("names %+v %v", names, err)
	}
	if shows, err := r.Scenes().XemShows(ctx); err != nil || !shows[70668] || len(shows) != 1 {
		t.Errorf("shows %v %v", shows, err)
	}
}

func TestBadRequests(t *testing.T) {
	ygg := httptest.NewServer((&Server{}).Handler())
	defer ygg.Close()
	get := func(path, ua string) int {
		req, _ := http.NewRequest("GET", ygg.URL+path, nil)
		req.Header.Set("User-Agent", ua)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	for _, path := range []string{"/v1/tmdb/series", "/v1/tmdb/series/x", "/v1/tmdb/movies/-1"} {
		if code := get(path, "ratatosk/test"); code != http.StatusBadRequest {
			t.Errorf("%s: %d", path, code)
		}
	}
	// only ratatosk may use the API; the probes stay open
	for _, ua := range []string{"", "curl/8.11.1", "Go-http-client/1.1", "sonarr/4"} {
		if code := get("/v1/tmdb/series?q=x", ua); code != http.StatusForbidden {
			t.Errorf("user agent %q: %d", ua, code)
		}
	}
	if code := get("/healthz", "Gatus/1.0"); code != http.StatusOK {
		t.Errorf("healthz: %d", code)
	}
}

// Cache-Control lets a CDN keep lookups for hours and searches for an hour,
// never status, health or errors.
func TestCacheControl(t *testing.T) {
	up := upstream(t)
	defer up.Close()
	srv := &Server{
		TMDB:   metadata.NewTMDB(up.Client(), nil, "test", func() string { return "k" }, up.URL+"/tmdb/"),
		TVDB:   metadata.NewTVDB(up.Client(), nil, "test", func() (string, string) { return "", "" }, up.URL+"/tvdb/"),
		Scenes: metadata.NewSceneSource(up.Client(), nil, "test", up.URL+"/xem/"),
	}
	ygg := httptest.NewServer(srv.Handler())
	defer ygg.Close()
	for path, want := range map[string]string{
		"/v1/tmdb/series/1396":    lookupCache,
		"/v1/tmdb/series?q=serie": searchCache,
		"/v1/tmdb/tvdb/1":         notFoundCache,
		"/v1/tvdb/series/81189":   "no-store", // no key: 503
		"/v1/status":              "no-store",
		"/health":                 "no-store",
	} {
		req, _ := http.NewRequest("GET", ygg.URL+path, nil)
		req.Header.Set("User-Agent", "ratatosk/test")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Cache-Control"); got != want {
			t.Errorf("%s (%d): %q, want %q", path, resp.StatusCode, got, want)
		}
	}
}

// /health is for Gatus: 200 while every part works (TheTVDB may be off), 503
// with the failing part named when one does.
func TestHealth(t *testing.T) {
	xemDown := false
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/tmdb/configuration":
			w.Write([]byte(`{}`))
		case r.URL.Path == "/xem/havemap" && !xemDown:
			w.Write([]byte(`{"result":"success","data":[]}`))
		default:
			w.WriteHeader(502)
		}
	}))
	defer up.Close()
	srv := &Server{
		TMDB:   metadata.NewTMDB(up.Client(), nil, "test", func() string { return "k" }, up.URL+"/tmdb/"),
		TVDB:   metadata.NewTVDB(up.Client(), nil, "test", func() (string, string) { return "", "" }, up.URL+"/tvdb/"),
		Scenes: metadata.NewSceneSource(up.Client(), nil, "test", up.URL+"/xem/"),
	}
	ygg := httptest.NewServer(srv.Handler())
	defer ygg.Close()
	get := func() (int, map[string]string) {
		resp, err := http.Get(ygg.URL + "/health")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var h map[string]string
		json.NewDecoder(resp.Body).Decode(&h)
		return resp.StatusCode, h
	}
	if code, h := get(); code != 200 || h["status"] != "ok" || h["tmdb"] != "ok" || h["tvdb"] != "off" || h["xem"] != "ok" {
		t.Errorf("healthy: %d %v", code, h)
	}
	xemDown = true
	srv.checkedAt = time.Time{} // past the TTL
	if code, h := get(); code != 503 || h["status"] != "failing" || h["xem"] == "ok" || h["tmdb"] != "ok" {
		t.Errorf("xem down: %d %v", code, h)
	}
}

// A group is an id: anything else would reach other TMDB paths with the server's key.
func TestBadGroup(t *testing.T) {
	srv := &Server{TMDB: metadata.NewTMDB(http.DefaultClient, nil, "test", func() string { return "k" }, "http://127.0.0.1:1/")}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/tmdb/series/1?group=../../account", nil)
	req.Header.Set("User-Agent", "ratatosk/test")
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status %d", rec.Code)
	}
}

// Upstream failures are logged, not sent: their messages name upstream URLs.
func TestUpstreamErrorBody(t *testing.T) {
	rec := httptest.NewRecorder()
	reply(rec, nil, errors.New("Get \"https://api.example/?api_key=k\": boom"))
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "api_key") {
		t.Errorf("%d %q", rec.Code, rec.Body.String())
	}
}
