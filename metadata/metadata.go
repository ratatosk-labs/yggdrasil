// Package metadata fetches series and movie metadata: TMDB for movies and series,
// TheTVDB for series while it has a key, and scene names and numbering from XEM.
// Responses are cached so refreshes do not hammer the services; searches are not.
//
// ratatosk uses it through the interfaces below (TMDBSeries, SeriesProvider,
// MovieProvider, SceneProvider): either talking to the services directly, or
// through a yggdrasil server (Remote), which wraps this same package.
package metadata

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/ratatosk-labs/yggdrasil/redact"
)

// ErrNotFound is returned when the service does not know the ID.
var ErrNotFound = errors.New("metadata: not found")

type Series struct {
	TvdbID, TmdbID, AnidbID int
	ImdbID                  string
	Title, OriginalTitle    string
	SortTitle               string
	OriginalLanguage        string // the provider's ISO 639 code ("en", "jpn"), "" if unknown
	Status                  string // continuing, ended, upcoming
	Year                    int
	Network                 string
	Runtime                 int
	Overview, Poster        string
	Genres                  []string // TVDB genres
	AlternativeTitles       []string
	Seasons                 []int
	Episodes                []Episode
}

type Episode struct {
	TvdbID     int
	TmdbID     int // TMDB episode id: the same in every order of the series
	Season     int
	Number     int
	Absolute   int    // 0 when none
	AirDate    string // YYYY-MM-DD, "" when unknown
	AirDateUTC string // RFC 3339, "" when unknown
	Runtime    int    // minutes, 0 when unknown
	Title      string
}

type Movie struct {
	TmdbID            int
	ImdbID            string
	Title             string
	OriginalTitle     string
	SortTitle         string
	OriginalLanguage  string // TMDB's ISO 639-1 code, "" if unknown
	Status            string // lower-case TMDB status (released, in production, ...)
	Year              int
	Runtime           int
	CinemaRelease     string // YYYY-MM-DD or ""
	DigitalRelease    string
	PhysicalRelease   string
	AlternativeTitles []string
	Overview, Poster  string
}

// SeriesProvider looks up series on TheTVDB (TVDB ids).
type SeriesProvider interface {
	Series(ctx context.Context, tvdbID int) (*Series, error)
	SearchSeries(ctx context.Context, term string) ([]Series, error)
}

// TMDBSeries looks up series on TMDB (TMDB ids), in TMDB's own order or in
// one of the series' episode groups.
type TMDBSeries interface {
	Series(ctx context.Context, tmdbID int, group string) (*Series, error)
	SearchSeries(ctx context.Context, term string) ([]Series, error)
	EpisodeGroups(ctx context.Context, tmdbID int) ([]EpisodeGroup, error)
	FindByTvdb(ctx context.Context, tvdbID int) (int, error)
}

// MovieProvider looks up movies (TMDB ids).
type MovieProvider interface {
	Movie(ctx context.Context, tmdbID int) (*Movie, error)
	SearchMovies(ctx context.Context, term string) ([]Movie, error)
}

// Xem gives XEM scene numbering by TVDB id (SceneSource).
type Xem interface {
	XemShows(ctx context.Context) (map[int]bool, error)
	XemMappings(ctx context.Context, tvdbID int) ([]XemMapping, error)
	XemTvdbNumbers(ctx context.Context, tvdbID int) ([]XemNumber, error)
}

// SceneProvider gives scene names and XEM numbering (SceneSource).
type SceneProvider interface {
	Xem
	Names(ctx context.Context) ([]*SceneMapping, error)
}

// Cache stores raw responses by key.
type Cache interface {
	Get(ctx context.Context, key string) (body []byte, fetched time.Time, ok bool)
	Put(ctx context.Context, key string, body []byte, fetched time.Time)
}

// fetcher does cached GETs of JSON documents.
type fetcher struct {
	client  *http.Client
	cache   Cache // may be nil
	ttl     time.Duration
	headers map[string]string
	now     func() time.Time
	// headerTimeout gives up on a request without an answer (default 10s).
	headerTimeout time.Duration
	// auth adds credentials to a request; they are not part of the cache key.
	auth func(ctx context.Context, req *http.Request) error
	// reauth drops credentials the service refused (401), so the retry gets new ones.
	reauth func()
	// inflight joins concurrent requests for one URL: a burst on a cold cache
	// asks the service once.
	inflight singleflight.Group
}

// getJSON fetches url (or uses a cached copy younger than ttl) into v. While
// the service is unreachable or failing, an older cached copy is used instead.
func (f *fetcher) getJSON(ctx context.Context, url string, v any) error {
	var stale []byte
	if f.cache != nil {
		if body, at, ok := f.cache.Get(ctx, url); ok {
			if f.now().Sub(at) < f.ttl {
				return json.Unmarshal(body, v)
			}
			stale = body
		}
	}
	err := f.fetchShared(ctx, url, v)
	if err != nil {
		var se *statusError
		down := !errors.Is(err, ErrNotFound) && ctx.Err() == nil && (!errors.As(err, &se) || se.code >= 500)
		if stale != nil && down {
			slog.Warn("metadata service failing, using the cached copy", "err", err)
			return json.Unmarshal(stale, v)
		}
		return err
	}
	return nil
}

// fetchShared fetches url into v and caches it, joining a request for url
// already under way.
func (f *fetcher) fetchShared(ctx context.Context, url string, v any) error {
	led := false
	res, err, _ := f.inflight.Do(url, func() (any, error) {
		led = true
		body, err := f.fetch(ctx, url, v)
		if err == nil && f.cache != nil {
			f.cache.Put(ctx, url, body, f.now())
		}
		return body, err
	})
	if led {
		return err
	}
	if err != nil && ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		// the caller that made the request went away; ask again
		return f.fetchShared(ctx, url, v)
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(res.([]byte), v)
}

// search fetches url into v without the cache: results change as the
// services learn new titles, and every typed term would leave a row behind.
func (f *fetcher) search(ctx context.Context, url string, v any) error {
	_, err := f.fetch(ctx, url, v)
	return err
}

type statusError struct {
	url, status string
	code        int
	retryAfter  time.Duration
}

func (e *statusError) Error() string { return fmt.Sprintf("metadata: GET %s: %s", e.url, e.status) }

// fetch gets url into v. The services stall now and then: a request with no
// answer within the header timeout is given up and, like a transport error
// or a 5xx, tried once more.
func (f *fetcher) fetch(ctx context.Context, url string, v any) ([]byte, error) {
	var err error
	for range 2 {
		var body []byte
		var stalled bool
		body, stalled, err = f.fetchOnce(ctx, url, v)
		var se *statusError
		if errors.As(err, &se) && se.code == http.StatusTooManyRequests && ctx.Err() == nil {
			wait(ctx, se.retryAfter) // TMDB limits requests per IP
			continue
		}
		if errors.As(err, &se) && se.code == http.StatusUnauthorized && f.reauth != nil && ctx.Err() == nil {
			f.reauth()
			continue
		}
		retry := ctx.Err() == nil && (stalled || errors.As(err, &se) && se.code >= 500 ||
			err != nil && !errors.As(err, &se) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrNoKey) && !isJSONError(err))
		if !retry {
			return body, err
		}
		slog.Warn("metadata request failed, trying again", "url", url, "stalled", stalled, "err", err)
	}
	return nil, err
}

func isJSONError(err error) bool {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	return errors.As(err, &se) || errors.As(err, &te)
}

func (f *fetcher) fetchOnce(ctx context.Context, url string, v any) (_ []byte, stalled bool, _ error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var gaveUp atomic.Bool
	timer := time.AfterFunc(cmp.Or(f.headerTimeout, 10*time.Second), func() { gaveUp.Store(true); cancel() })
	body, err := f.request(ctx, url, v, timer)
	return body, gaveUp.Load(), err
}

func (f *fetcher) request(ctx context.Context, url string, v any, timer *time.Timer) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	for k, val := range f.headers {
		req.Header.Set(k, val)
	}
	if f.auth != nil {
		if err := f.auth(ctx, req); err != nil {
			return nil, err
		}
	}
	start := time.Now()
	resp, err := f.client.Do(req)
	timer.Stop()          // the body may take longer
	err = redact.Err(err) // auth may have put a key in the request's query
	if d := time.Since(start); d > 3*time.Second {
		// the services stall now and then
		slog.Warn("slow metadata request", "host", req.URL.Host, "path", req.URL.Path, "took", d.Round(time.Millisecond), "err", err)
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		ra, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
		return nil, &statusError{url, resp.Status, resp.StatusCode, time.Duration(ra) * time.Second}
	}
	if err := json.Unmarshal(body, v); err != nil {
		return nil, fmt.Errorf("metadata: %s: %w", url, err)
	}
	return body, nil
}

// Anime reports the "Anime" genre (TVDB's; TMDB series get it for Japanese animation).
func (s *Series) Anime() bool { return slices.Contains(s.Genres, "Anime") }

// wait sleeps d, at least 1s and at most 10s, or until ctx ends.
func wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(min(max(d, time.Second), 10*time.Second))
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
func year(date string) int {
	if len(date) < 4 {
		return 0
	}
	y, _ := strconv.Atoi(date[:4])
	return y
}

// SortTitle lowercases and drops a leading article, as the arrs sort.
func SortTitle(title string) string {
	t := strings.ToLower(strings.TrimSpace(title))
	for _, a := range []string{"the ", "a ", "an "} {
		if rest, ok := strings.CutPrefix(t, a); ok && rest != "" {
			return rest
		}
	}
	return t
}
