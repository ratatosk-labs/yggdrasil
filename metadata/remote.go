package metadata

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Remote asks a yggdrasil server instead of the services: the same lookups as
// TMDB, TVDB and SceneSource, with the server's keys and shared cache. Its
// answers are cached here too, briefly, so the client keeps working from its
// last copy while the server is down.
type Remote struct {
	f    *fetcher
	base string
}

// NewRemote creates a client for the yggdrasil server at base.
func NewRemote(client *http.Client, cache Cache, userAgent, base string) *Remote {
	return &Remote{base: strings.TrimSuffix(base, "/") + "/v1/",
		f: &fetcher{client: client, cache: cache, ttl: time.Hour, now: time.Now,
			headers: map[string]string{"User-Agent": userAgent}}}
}

// Status is what a yggdrasil server has keys for; with a check, whether they
// work (an error message when not).
type Status struct {
	TMDB      bool   `json:"tmdb"`
	TVDB      bool   `json:"tvdb"`
	TMDBError string `json:"tmdbError,omitempty"`
	TVDBError string `json:"tvdbError,omitempty"`
	XEMError  string `json:"xemError,omitempty"`
}

// Status asks the server which keys it has and whether they work: one call
// for both services.
func (r *Remote) Status(ctx context.Context) (*Status, error) { return r.status(ctx, true) }

func (r *Remote) status(ctx context.Context, check bool) (*Status, error) {
	var s Status
	if check {
		return &s, r.f.search(ctx, r.base+"status?check=1", &s)
	}
	return &s, r.f.getJSON(ctx, r.base+"status", &s)
}

func checked(on bool, msg string) error {
	switch {
	case !on:
		return ErrNoKey
	case msg != "":
		return errors.New(msg)
	}
	return nil
}

// TMDB is the server's TMDB: series and movies.
func (r *Remote) TMDB() *RemoteTMDB { return &RemoteTMDB{r} }

// TVDB is the server's TheTVDB.
func (r *Remote) TVDB() *RemoteTVDB { return &RemoteTVDB{r} }

// Scenes is the server's XEM.
func (r *Remote) Scenes() *RemoteScenes { return &RemoteScenes{r} }

type RemoteTMDB struct{ r *Remote }

// Check asks the server whether its TMDB key works.
func (t *RemoteTMDB) Check(ctx context.Context) error {
	s, err := t.r.status(ctx, true)
	if err != nil {
		return err
	}
	return checked(s.TMDB, s.TMDBError)
}

func (t *RemoteTMDB) Series(ctx context.Context, id int, group string) (*Series, error) {
	var s Series
	u := fmt.Sprintf("%stmdb/series/%d", t.r.base, id)
	if group != "" {
		u += "?group=" + url.QueryEscape(group)
	}
	return &s, t.r.f.getJSON(ctx, u, &s)
}

func (t *RemoteTMDB) SearchSeries(ctx context.Context, term string) ([]Series, error) {
	var out []Series
	return out, t.r.f.search(ctx, t.r.base+"tmdb/series?q="+url.QueryEscape(term), &out)
}

func (t *RemoteTMDB) EpisodeGroups(ctx context.Context, id int) ([]EpisodeGroup, error) {
	var out []EpisodeGroup
	return out, t.r.f.getJSON(ctx, fmt.Sprintf("%stmdb/series/%d/groups", t.r.base, id), &out)
}

func (t *RemoteTMDB) FindByTvdb(ctx context.Context, tvdbID int) (int, error) {
	var v struct {
		TmdbID int `json:"tmdbId"`
	}
	return v.TmdbID, t.r.f.getJSON(ctx, fmt.Sprintf("%stmdb/tvdb/%d", t.r.base, tvdbID), &v)
}

func (t *RemoteTMDB) Movie(ctx context.Context, id int) (*Movie, error) {
	var m Movie
	return &m, t.r.f.getJSON(ctx, fmt.Sprintf("%stmdb/movies/%d", t.r.base, id), &m)
}

func (t *RemoteTMDB) SearchMovies(ctx context.Context, term string) ([]Movie, error) {
	var out []Movie
	return out, t.r.f.search(ctx, t.r.base+"tmdb/movies?q="+url.QueryEscape(term), &out)
}

type RemoteTVDB struct{ r *Remote }

// On reports whether the server has a TheTVDB key.
func (t *RemoteTVDB) On() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s, err := t.r.status(ctx, false)
	return err == nil && s.TVDB
}

// Check asks the server whether its TheTVDB key works.
func (t *RemoteTVDB) Check(ctx context.Context) error {
	s, err := t.r.status(ctx, true)
	if err != nil {
		return err
	}
	return checked(s.TVDB, s.TVDBError)
}

func (t *RemoteTVDB) Series(ctx context.Context, id int) (*Series, error) {
	var s Series
	return &s, t.r.f.getJSON(ctx, fmt.Sprintf("%stvdb/series/%d", t.r.base, id), &s)
}

func (t *RemoteTVDB) SearchSeries(ctx context.Context, term string) ([]Series, error) {
	var out []Series
	return out, t.r.f.search(ctx, t.r.base+"tvdb/series?q="+url.QueryEscape(term), &out)
}

type RemoteScenes struct{ r *Remote }

func (s *RemoteScenes) Names(ctx context.Context) ([]*SceneMapping, error) {
	var out []*SceneMapping
	if err := s.r.f.getJSON(ctx, s.r.base+"xem/names", &out); err != nil {
		return nil, err
	}
	for _, m := range out {
		m.Type = "XemService"
	}
	return out, nil
}

func (s *RemoteScenes) XemShows(ctx context.Context) (map[int]bool, error) {
	var ids []int
	if err := s.r.f.getJSON(ctx, s.r.base+"xem/shows", &ids); err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

func (s *RemoteScenes) XemMappings(ctx context.Context, tvdbID int) ([]XemMapping, error) {
	var out []XemMapping
	return out, s.r.f.getJSON(ctx, fmt.Sprintf("%sxem/%d/mappings", s.r.base, tvdbID), &out)
}

func (s *RemoteScenes) XemTvdbNumbers(ctx context.Context, tvdbID int) ([]XemNumber, error) {
	var out []XemNumber
	return out, s.r.f.getJSON(ctx, fmt.Sprintf("%sxem/%d/numbers", s.r.base, tvdbID), &out)
}

var (
	_ TMDBSeries     = (*RemoteTMDB)(nil)
	_ MovieProvider  = (*RemoteTMDB)(nil)
	_ SeriesProvider = (*RemoteTVDB)(nil)
	_ SceneProvider  = (*RemoteScenes)(nil)
)
