package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memCache map[string][]byte

func (m memCache) Get(_ context.Context, k string) ([]byte, time.Time, bool) {
	b, ok := m[k]
	return b, time.Now(), ok
}
func (m memCache) Put(_ context.Context, k string, b []byte, _ time.Time) { m[k] = b }

const show = `{"id":1396,"name":"The Series","original_name":"Serie","original_language":"ja","first_air_date":"2008-01-20",
"status":"Ended","episode_run_time":[48],"networks":[{"name":"AMC"}],"genres":[{"id":16,"name":"Animation"}],"poster_path":"/p.jpg",
"seasons":[{"season_number":0},{"season_number":1},{"season_number":2}],"external_ids":{"imdb_id":"tt0903747","tvdb_id":81189},
"alternative_titles":{"results":[{"title":"Alt"},{"title":"The Series"}]}}`

const seasons = `{"id":1396,"season/0":{"episodes":[{"season_number":0,"episode_number":1,"name":"Special"}]},
"season/1":{"episodes":[{"season_number":1,"episode_number":2,"name":"Two","air_date":"2008-01-27"},{"season_number":1,"episode_number":1,"name":"Pilot","air_date":"2008-01-20","runtime":58}]},
"season/2":{"episodes":[{"season_number":2,"episode_number":1,"name":"Three"}]}}`

const group = `{"groups":[{"name":"Part 2","order":2,"episodes":[{"name":"Three","order":0}]},
{"name":"Specials","order":0,"episodes":[{"name":"Special","order":0}]},
{"name":"Part 1","order":1,"episodes":[{"name":"Two","order":1},{"name":"Pilot","order":0}]}]}`

func tmdbServer(t *testing.T, hits *int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		if r.URL.Query().Get("api_key") != "k" || r.Header.Get("User-Agent") != "test" {
			t.Errorf("key %q, user agent %q", r.URL.Query().Get("api_key"), r.Header.Get("User-Agent"))
		}
		switch r.URL.Path {
		case "/tv/1396":
			if strings.Contains(r.URL.Query().Get("append_to_response"), "season/") {
				w.Write([]byte(seasons))
			} else {
				w.Write([]byte(show))
			}
		case "/tv/episode_group/g1":
			w.Write([]byte(group))
		case "/tv/1396/episode_groups":
			w.Write([]byte(`{"results":[{"id":"g1","name":"Parts","type":6,"episode_count":4,"group_count":3}]}`))
		case "/find/81189":
			w.Write([]byte(`{"tv_results":[{"id":1396}]}`))
		case "/search/tv":
			if r.URL.Query().Get("query") != "The Series" {
				t.Errorf("search query %v", r.URL.Query())
			}
			w.Write([]byte(`{"results":[` + show + `]}`))
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestTMDB(t *testing.T) {
	hits := 0
	srv := tmdbServer(t, &hits)
	defer srv.Close()
	cache := memCache{}
	tm := NewTMDB(srv.Client(), cache, "test", func() string { return "k" }, srv.URL+"/")
	ctx := context.Background()

	s, err := tm.Series(ctx, 1396, "")
	if err != nil {
		t.Fatal(err)
	}
	if s.Title != "The Series" || s.SortTitle != "series" || s.Year != 2008 || s.Status != "ended" || s.TvdbID != 81189 ||
		s.ImdbID != "tt0903747" || s.OriginalLanguage != "ja" || !s.Anime() || s.Runtime != 48 || s.Network != "AMC" ||
		s.Poster != "https://image.tmdb.org/t/p/w500/p.jpg" || !slices.Equal(s.AlternativeTitles, []string{"Alt", "Serie"}) ||
		!slices.Equal(s.Seasons, []int{0, 1, 2}) {
		t.Errorf("%+v", s)
	}
	var got []string
	for _, e := range s.Episodes {
		got = append(got, fmt.Sprintf("%dx%d/%d %s %s", e.Season, e.Number, e.Absolute, e.Title, e.AirDateUTC))
	}
	want := []string{"0x1/0 Special ", "1x1/1 Pilot 2008-01-20T00:00:00Z", "1x2/2 Two 2008-01-27T00:00:00Z", "2x1/3 Three "}
	if !slices.Equal(got, want) {
		t.Errorf("episodes %q, want %q", got, want)
	}
	for k := range cache {
		if strings.Contains(k, "api_key") {
			t.Errorf("key in cache key %q", k)
		}
	}
	if _, err := tm.Series(ctx, 1396, ""); err != nil || hits != 2 {
		t.Errorf("second lookup not cached: hits %d, %v", hits, err)
	}

	s, err = tm.Series(ctx, 1396, "g1")
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, e := range s.Episodes {
		got = append(got, fmt.Sprintf("%dx%d/%d %s", e.Season, e.Number, e.Absolute, e.Title))
	}
	if want := []string{"0x1/0 Special", "1x1/1 Pilot", "1x2/2 Two", "2x1/3 Three"}; !slices.Equal(got, want) {
		t.Errorf("group episodes %q, want %q", got, want)
	}
	if g, err := tm.EpisodeGroups(ctx, 1396); err != nil || len(g) != 1 || g[0].Type != "Production" || g[0].Seasons != 3 {
		t.Errorf("groups %+v %v", g, err)
	}
	if id, err := tm.FindByTvdb(ctx, 81189); err != nil || id != 1396 {
		t.Errorf("find %d %v", id, err)
	}
	if res, err := tm.SearchSeries(ctx, " The Series "); err != nil || len(res) != 1 || res[0].TmdbID != 1396 {
		t.Errorf("search: %v %v", res, err)
	}
	if _, err := tm.Series(ctx, 1, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing show: %v", err)
	}
	if _, err := NewTMDB(srv.Client(), nil, "test", func() string { return "" }, srv.URL+"/").Series(ctx, 1396, ""); !errors.Is(err, ErrNoKey) {
		t.Errorf("without a key: %v", err)
	}
}

func TestTVDB(t *testing.T) {
	logins := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			logins++
			var b map[string]string
			json.NewDecoder(r.Body).Decode(&b)
			if b["apikey"] != "k" || b["pin"] != "p" {
				w.WriteHeader(401)
				return
			}
			w.Write([]byte(`{"data":{"token":"tok"}}`))
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/series/81189/extended":
			w.Write([]byte(`{"data":{"id":81189,"name":"Serie","originalLanguage":"jpn","firstAired":"2008-01-20","averageRuntime":48,
"status":{"name":"Ended"},"originalNetwork":{"name":"AMC"},"genres":[{"name":"Anime"}],"aliases":[{"name":"Alt"}],
"remoteIds":[{"id":"tt0903747","sourceName":"IMDB"},{"id":"1396","sourceName":"TheMovieDB.com"}],
"translations":{"nameTranslations":[{"name":"The Series","language":"eng"}]}}}`))
		case "/series/81189/episodes/official/eng":
			if r.URL.Query().Get("page") == "0" {
				w.Write([]byte(`{"data":{"episodes":[{"id":1,"seasonNumber":1,"number":1,"absoluteNumber":1,"name":"Pilot","aired":"2008-01-20"}]},"links":{"next":"x"}}`))
			} else {
				w.Write([]byte(`{"data":{"episodes":[{"id":2,"seasonNumber":0,"number":1,"name":"Special"}]},"links":{"next":null}}`))
			}
		case "/search":
			w.Write([]byte(`{"data":[{"tvdb_id":"81189","name":"Serie","translations":{"eng":"The Series"},"year":"2008"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tv := NewTVDB(srv.Client(), memCache{}, "test", func() (string, string) { return "k", "p" }, srv.URL+"/")
	ctx := context.Background()
	s, err := tv.Series(ctx, 81189)
	if err != nil {
		t.Fatal(err)
	}
	if s.Title != "The Series" || s.SortTitle != "series" || s.TmdbID != 1396 || s.ImdbID != "tt0903747" || !s.Anime() ||
		s.OriginalLanguage != "jpn" || s.Status != "ended" || len(s.Episodes) != 2 || s.Episodes[0].Absolute != 1 ||
		!slices.Equal(s.Seasons, []int{1, 0}) {
		t.Errorf("%+v", s)
	}
	if res, err := tv.SearchSeries(ctx, "serie"); err != nil || len(res) != 1 || res[0].Title != "The Series" || res[0].Year != 2008 ||
		!res[0].Anime() || res[0].TmdbID != 1396 {
		t.Errorf("search %+v %v", res, err)
	}
	if err := tv.Check(ctx); err != nil {
		t.Errorf("check: %v", err)
	}
	if logins != 1 { // the check reuses the token
		t.Errorf("logins %d, want 1", logins)
	}
	bad := NewTVDB(srv.Client(), nil, "test", func() (string, string) { return "k", "" }, srv.URL+"/")
	if err := bad.Check(ctx); err == nil {
		t.Error("login without the PIN should fail")
	}
	if off := NewTVDB(srv.Client(), nil, "test", func() (string, string) { return "", "" }, srv.URL+"/"); off.On() {
		t.Error("on without a key")
	}
}

// TheTVDB lists English aliases among the translations (81189 has "Breaking Bad:
// Original Minisodes"): an English series keeps its own name, others take the
// primary English translation.
func TestTVDBEnglishName(t *testing.T) {
	type tr = struct {
		Name      string `json:"name"`
		Language  string `json:"language"`
		IsAlias   bool   `json:"isAlias"`
		IsPrimary bool   `json:"isPrimary"`
	}
	for _, c := range []struct {
		lang, name, want string
		trs              []tr
	}{
		{"eng", "Breaking Bad", "Breaking Bad", []tr{{"Breaking Bad", "eng", false, true}, {"Breaking Bad: Original Minisodes", "eng", true, false}}},
		{"jpn", "進撃の巨人", "Attack on Titan", []tr{{"Shingeki", "eng", true, false}, {"Attack on Titan", "eng", false, true}, {"AoT", "eng", false, false}}},
		{"jpn", "進撃の巨人", "AoT", []tr{{"Shingeki", "eng", true, false}, {"AoT", "eng", false, false}}},
		{"jpn", "進撃の巨人", "進撃の巨人", nil},
	} {
		var r tvdbSeries
		r.Name, r.OriginalLanguage = c.name, c.lang
		b, _ := json.Marshal(map[string]any{"nameTranslations": c.trs})
		json.Unmarshal(b, &r.Translations)
		if got := mapTVDBSeries(r).Title; got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

const movie = `{"id":603,"imdb_id":"tt0133093","title":"The Matrix","original_title":"The Matrix","original_language":"en",
"status":"Released","release_date":"1999-03-30","runtime":136,"poster_path":"/m.jpg",
"release_dates":{"results":[{"iso_3166_1":"US","release_dates":[{"release_date":"1999-03-31T00:00:00.000Z","type":3},{"release_date":"1999-03-24T00:00:00.000Z","type":1},{"release_date":"1999-11-25T00:00:00.000Z","type":5}]},
{"iso_3166_1":"DE","release_dates":[{"release_date":"1999-06-17T00:00:00.000Z","type":3},{"release_date":"2001-03-19T00:00:00.000Z","type":4}]}]},
"alternative_titles":{"titles":[{"title":"Matrix","iso_3166_1":"FR"}]}}`

func TestTMDBMovies(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch {
		case r.URL.Path == "/movie/603":
			w.Write([]byte(movie))
		case r.URL.Path == "/search/movie":
			if r.URL.Query().Get("query") != "The Matrix" || r.URL.Query().Get("year") != "1999" {
				t.Errorf("search query %q", r.URL.RawQuery)
			}
			w.Write([]byte(`{"results":[` + movie + `]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ra := NewTMDB(srv.Client(), memCache{}, "test", func() string { return "k" }, srv.URL+"/")
	ctx := context.Background()
	m, err := ra.Movie(ctx, 603)
	if err != nil {
		t.Fatal(err)
	}
	if m.Year != 1999 || m.CinemaRelease != "1999-03-31" || m.PhysicalRelease != "1999-11-25" || m.DigitalRelease != "2001-03-19" ||
		m.OriginalLanguage != "en" || m.SortTitle != "matrix" || m.Status != "released" || len(m.AlternativeTitles) != 1 || m.Poster != "https://image.tmdb.org/t/p/w500/m.jpg" {
		t.Errorf("%+v", m)
	}
	if _, err := ra.Movie(ctx, 603); err != nil || hits != 1 {
		t.Errorf("not cached: %d %v", hits, err)
	}
	if res, err := ra.SearchMovies(ctx, "The Matrix (1999)"); err != nil || len(res) != 1 {
		t.Errorf("search: %v %v", res, err)
	}
	if _, err := ra.Movie(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing movie: %v", err)
	}
}

// agedCache stores when each body was fetched, so tests can let entries expire.
type agedCache map[string]struct {
	body []byte
	at   time.Time
}

func (c agedCache) Get(_ context.Context, k string) ([]byte, time.Time, bool) {
	e, ok := c[k]
	return e.body, e.at, ok
}
func (c agedCache) Put(_ context.Context, k string, b []byte, at time.Time) {
	c[k] = struct {
		body []byte
		at   time.Time
	}{b, at}
}

func TestSearchesAreNotCached(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Write([]byte(`{"results":[` + movie + `]}`))
	}))
	defer srv.Close()
	cache := agedCache{}
	ra := NewTMDB(srv.Client(), cache, "test", func() string { return "k" }, srv.URL+"/")
	for range 2 {
		if _, err := ra.SearchMovies(context.Background(), "the matrix"); err != nil {
			t.Fatal(err)
		}
	}
	if hits != 2 || len(cache) != 0 {
		t.Errorf("hits %d, cached %d; searches should always ask the service and leave nothing cached", hits, len(cache))
	}
}

func TestStaleCacheServesWhileServiceIsDown(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/movie/1" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			w.Write([]byte(movie))
		}
	}))
	defer srv.Close()
	cache := agedCache{}
	ra := NewTMDB(srv.Client(), cache, "test", func() string { return "k" }, srv.URL+"/")
	now := time.Now()
	ra.f.now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := ra.Movie(ctx, 603); err != nil {
		t.Fatal(err)
	}

	now = now.Add(48 * time.Hour)
	status = http.StatusBadGateway
	if m, err := ra.Movie(ctx, 603); err != nil || m.Title != "The Matrix" {
		t.Errorf("5xx with an expired copy: %v %v", m, err)
	}
	if _, err := ra.Movie(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("404 is still not found: %v", err)
	}
	if _, err := ra.Movie(ctx, 2); err == nil {
		t.Error("5xx without a cached copy should fail")
	}

	srv.Close() // unreachable
	if m, err := ra.Movie(ctx, 603); err != nil || m.Title != "The Matrix" {
		t.Errorf("unreachable with an expired copy: %v %v", m, err)
	}
}

// A request with no answer within the header timeout, a transport error or
// a 5xx is tried once more, a 429 after a pause; a 404 is not.
func TestFetchRetries(t *testing.T) {
	var calls atomic.Int32
	answers := map[string][]func(w http.ResponseWriter){
		"/stall": {func(http.ResponseWriter) { time.Sleep(300 * time.Millisecond) }, func(w http.ResponseWriter) { fmt.Fprint(w, `{"a":1}`) }},
		"/500":   {func(w http.ResponseWriter) { w.WriteHeader(502) }, func(w http.ResponseWriter) { fmt.Fprint(w, `{"a":2}`) }},
		"/404":   {func(w http.ResponseWriter) { w.WriteHeader(404) }, func(w http.ResponseWriter) { fmt.Fprint(w, `{"a":3}`) }},
		"/down":  {func(w http.ResponseWriter) { w.WriteHeader(503) }, func(w http.ResponseWriter) { w.WriteHeader(503) }},
		"/429":   {func(w http.ResponseWriter) { w.WriteHeader(429) }, func(w http.ResponseWriter) { fmt.Fprint(w, `{"a":4}`) }},
	}
	seen := map[string]int{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		mu.Lock()
		n := seen[r.URL.Path]
		seen[r.URL.Path]++
		mu.Unlock()
		answers[r.URL.Path][min(n, 1)](w)
	}))
	defer srv.Close()
	f := &fetcher{client: srv.Client(), now: time.Now, headerTimeout: 100 * time.Millisecond}
	for _, c := range []struct {
		path  string
		want  int
		calls int
		err   bool
	}{{"/stall", 1, 2, false}, {"/500", 2, 2, false}, {"/404", 0, 1, true}, {"/down", 0, 2, true}, {"/429", 4, 2, false}} {
		calls.Store(0)
		var v struct{ A int }
		_, err := f.fetch(context.Background(), srv.URL+c.path, &v)
		if (err != nil) != c.err || v.A != c.want || int(calls.Load()) != c.calls {
			t.Errorf("%s: a=%d calls=%d err=%v", c.path, v.A, calls.Load(), err)
		}
	}
}

// A v3 TMDB key travels in the query: a transport error must not carry it into
// logs or answers.
func TestTransportErrorHidesKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		c.Close() // no answer at all
	}))
	defer srv.Close()
	tm := NewTMDB(srv.Client(), nil, "test", func() string { return "secretkey" }, srv.URL+"/")
	_, err := tm.Movie(context.Background(), 1)
	if err == nil || strings.Contains(err.Error(), "secretkey") {
		t.Errorf("err %v", err)
	}
}

// TheTVDB may drop a token before its month is up: a 401 logs in again.
func TestTVDBRelogin(t *testing.T) {
	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/login" {
			if r.UserAgent() != "test" {
				t.Errorf("login user agent %q", r.UserAgent())
			}
			fmt.Fprintf(w, `{"data":{"token":"tok%d"}}`, logins.Add(1))
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok2" { // the first token is refused
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	tv := NewTVDB(srv.Client(), nil, "test", func() (string, string) { return "k", "" }, srv.URL+"/")
	if _, err := tv.SearchSeries(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if n := logins.Load(); n != 2 {
		t.Errorf("logins %d, want 2", n)
	}
}

// Concurrent requests for one URL on a cold cache ask the service once.
func TestFetchJoined(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(200 * time.Millisecond)
		fmt.Fprint(w, `{"n":1}`)
	}))
	defer srv.Close()
	f := &fetcher{client: srv.Client(), now: time.Now}
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			var v struct{ N int }
			if err := f.getJSON(context.Background(), srv.URL, &v); err != nil || v.N != 1 {
				t.Error(v, err)
			}
		})
	}
	wg.Wait()
	if n := hits.Load(); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

// A joined request whose maker went away is asked again for the others.
func TestFetchJoinedCancel(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{"n":1}`)
	}))
	defer srv.Close()
	f := &fetcher{client: srv.Client(), now: time.Now}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { f.getJSON(ctx, srv.URL, &struct{}{}) })
	for hits.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	errc := make(chan error)
	var v struct{ N int }
	go func() { errc <- f.getJSON(context.Background(), srv.URL, &v) }()
	time.Sleep(50 * time.Millisecond) // joined
	cancel()
	if err := <-errc; err != nil || v.N != 1 {
		t.Error(v, err)
	}
	wg.Wait()
}
