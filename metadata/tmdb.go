package metadata

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// TMDB reads TV series from TMDB's v3 API. Key is a v3 API key or a v4 read
// access token; it is sent per request, so it never lands in the cache keys.
type TMDB struct {
	f    *fetcher
	base string
	key  func() string
}

// NewTMDB creates a client; base defaults to TMDB's API.
func NewTMDB(client *http.Client, cache Cache, userAgent string, key func() string, base string) *TMDB {
	t := &TMDB{base: cmp.Or(base, "https://api.themoviedb.org/3/"), key: key}
	t.f = &fetcher{client: client, cache: cache, ttl: 12 * time.Hour, now: time.Now,
		headers: map[string]string{"User-Agent": userAgent}, auth: t.auth}
	return t
}

// On reports whether a key is set.
func (t *TMDB) On() bool { return tmdbKey(t.key) != "" }

// ErrNoKey is returned while a service has no key.
var ErrNoKey = fmt.Errorf("metadata: not set up: API key missing")

func (t *TMDB) auth(_ context.Context, req *http.Request) error {
	k := tmdbKey(t.key)
	switch {
	case k == "":
		return ErrNoKey
	case strings.Contains(k, "."): // a v4 read access token (JWT)
		req.Header.Set("Authorization", "Bearer "+k)
	default:
		q := req.URL.Query()
		q.Set("api_key", k)
		req.URL.RawQuery = q.Encode()
	}
	return nil
}

// Check asks TMDB whether the key works.
func (t *TMDB) Check(ctx context.Context) error {
	var v struct{}
	return t.f.search(ctx, t.base+"configuration", &v)
}

type tmdbEpisode struct {
	ID            int    `json:"id"`
	Name          string `json:"name"`
	AirDate       string `json:"air_date"`
	Runtime       int    `json:"runtime"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	Order         int    `json:"order"`
}

type tmdbShow struct {
	ID               int    `json:"id"`
	Name             string `json:"name"`
	OriginalName     string `json:"original_name"`
	OriginalLanguage string `json:"original_language"`
	FirstAirDate     string `json:"first_air_date"`
	Status           string `json:"status"`
	Overview         string `json:"overview"`
	PosterPath       string `json:"poster_path"`
	EpisodeRunTime   []int  `json:"episode_run_time"`
	GenreIDs         []int  `json:"genre_ids"` // search results
	Genres           []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	} `json:"genres"`
	Networks []struct {
		Name string `json:"name"`
	} `json:"networks"`
	Seasons []struct {
		SeasonNumber int `json:"season_number"`
	} `json:"seasons"`
	ExternalIDs struct {
		ImdbID string `json:"imdb_id"`
		TvdbID int    `json:"tvdb_id"`
	} `json:"external_ids"`
	AlternativeTitles struct {
		Results []struct {
			Title string `json:"title"`
		} `json:"results"`
	} `json:"alternative_titles"`
}

const tmdbAnimation = 16

// Series reads a series in TMDB's own order, or in episode group group.
func (t *TMDB) Series(ctx context.Context, id int, group string) (*Series, error) {
	var r tmdbShow
	if err := t.f.getJSON(ctx, t.base+"tv/"+strconv.Itoa(id)+"?language=en-US&append_to_response=external_ids,alternative_titles", &r); err != nil {
		return nil, fmt.Errorf("series tmdb %d: %w", id, err)
	}
	s := mapTMDBShow(r)
	var eps []tmdbEpisode
	var err error
	if group == "" {
		eps, err = t.seasons(ctx, id, r)
	} else {
		eps, err = t.group(ctx, group)
	}
	if err != nil {
		return nil, fmt.Errorf("series tmdb %d: %w", id, err)
	}
	s.Episodes = absolute(eps)
	s.Seasons = nil
	for _, e := range s.Episodes {
		if !slices.Contains(s.Seasons, e.Season) {
			s.Seasons = append(s.Seasons, e.Season)
		}
	}
	if group == "" { // seasons without episodes yet
		for _, se := range r.Seasons {
			if !slices.Contains(s.Seasons, se.SeasonNumber) {
				s.Seasons = append(s.Seasons, se.SeasonNumber)
			}
		}
	}
	slices.Sort(s.Seasons)
	return &s, nil
}

// seasons reads every season's episodes, 20 seasons per request (TMDB's
// append_to_response limit).
func (t *TMDB) seasons(ctx context.Context, id int, r tmdbShow) ([]tmdbEpisode, error) {
	var out []tmdbEpisode
	for chunk := range slices.Chunk(r.Seasons, 20) {
		names := make([]string, 0, len(chunk))
		for _, se := range chunk {
			names = append(names, "season/"+strconv.Itoa(se.SeasonNumber))
		}
		var raw map[string]json.RawMessage
		if err := t.f.getJSON(ctx, t.base+"tv/"+strconv.Itoa(id)+"?language=en-US&append_to_response="+strings.Join(names, ","), &raw); err != nil {
			return nil, err
		}
		for _, n := range names {
			var se struct {
				Episodes []tmdbEpisode `json:"episodes"`
			}
			if b, ok := raw[n]; ok {
				if err := json.Unmarshal(b, &se); err != nil {
					return nil, err
				}
			}
			out = append(out, se.Episodes...)
		}
	}
	return out, nil
}

var specialsGroup = regexp.MustCompile(`(?i)special|extra|bonus|ova`)

type tmdbGroup struct {
	Name     string        `json:"name"`
	Order    int           `json:"order"`
	Episodes []tmdbEpisode `json:"episodes"`
}

// group reads an episode group: its groups become seasons in their order
// (specials, by name, season 0) and their episodes are numbered from 1.
func (t *TMDB) group(ctx context.Context, id string) ([]tmdbEpisode, error) {
	var r struct {
		Groups []tmdbGroup `json:"groups"`
	}
	if err := t.f.getJSON(ctx, t.base+"tv/episode_group/"+url.PathEscape(id), &r); err != nil {
		return nil, fmt.Errorf("episode group %s: %w", id, err)
	}
	slices.SortStableFunc(r.Groups, func(a, b tmdbGroup) int { return a.Order - b.Order })
	var out []tmdbEpisode
	season, specials := 0, 0
	for _, g := range r.Groups {
		special := specialsGroup.MatchString(g.Name)
		if !special {
			season++
		}
		slices.SortStableFunc(g.Episodes, func(a, b tmdbEpisode) int { return a.Order - b.Order })
		for i, e := range g.Episodes {
			if special {
				specials++
				e.SeasonNumber, e.EpisodeNumber = 0, specials
			} else {
				e.SeasonNumber, e.EpisodeNumber = season, i+1
			}
			out = append(out, e)
		}
	}
	return out, nil
}

// absolute numbers the regular episodes in order, as TVDB's absolute order
// does for most series: TMDB has no absolute numbers of its own.
func absolute(eps []tmdbEpisode) []Episode {
	slices.SortStableFunc(eps, func(a, b tmdbEpisode) int {
		return cmp.Or(cmp.Compare(a.SeasonNumber, b.SeasonNumber), cmp.Compare(a.EpisodeNumber, b.EpisodeNumber))
	})
	out := make([]Episode, 0, len(eps))
	abs := 0
	for _, e := range eps {
		ep := Episode{TmdbID: e.ID, Season: e.SeasonNumber, Number: e.EpisodeNumber, Title: e.Name, AirDate: e.AirDate,
			AirDateUTC: airDateUTC(e.AirDate), Runtime: e.Runtime}
		if e.SeasonNumber > 0 {
			abs++
			ep.Absolute = abs
		}
		out = append(out, ep)
	}
	return out
}

// airDateUTC is the start of the air date in UTC: TMDB has no air times.
func airDateUTC(date string) string {
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return ""
	}
	return date + "T00:00:00Z"
}

func mapTMDBShow(r tmdbShow) Series {
	s := Series{
		TmdbID: r.ID, TvdbID: r.ExternalIDs.TvdbID, ImdbID: r.ExternalIDs.ImdbID,
		Title: r.Name, OriginalTitle: r.OriginalName, SortTitle: SortTitle(r.Name),
		Status: tmdbStatus(r.Status), Year: year(r.FirstAirDate), Overview: r.Overview,
	}
	if r.PosterPath != "" {
		s.Poster = "https://image.tmdb.org/t/p/w500" + r.PosterPath
	}
	if len(r.EpisodeRunTime) > 0 {
		s.Runtime = r.EpisodeRunTime[0]
	}
	if len(r.Networks) > 0 {
		s.Network = r.Networks[0].Name
	}
	if r.OriginalLanguage != "" {
		s.OriginalLanguage = r.OriginalLanguage
	}
	animation := slices.Contains(r.GenreIDs, tmdbAnimation)
	for _, g := range r.Genres {
		s.Genres = append(s.Genres, g.Name)
		animation = animation || g.ID == tmdbAnimation
	}
	if animation && r.OriginalLanguage == "ja" { // TMDB has no anime genre
		s.Genres = append(s.Genres, "Anime")
	}
	for _, a := range r.AlternativeTitles.Results {
		if a.Title != s.Title && !slices.Contains(s.AlternativeTitles, a.Title) {
			s.AlternativeTitles = append(s.AlternativeTitles, a.Title)
		}
	}
	if s.OriginalTitle != "" && s.OriginalTitle != s.Title && !slices.Contains(s.AlternativeTitles, s.OriginalTitle) {
		s.AlternativeTitles = append(s.AlternativeTitles, s.OriginalTitle)
	}
	return s
}

func tmdbStatus(s string) string {
	switch s {
	case "Returning Series":
		return "continuing"
	case "Ended", "Canceled":
		return "ended"
	case "":
		return ""
	}
	return "upcoming" // In Production, Planned, Pilot
}

// SearchSeries searches TMDB by title; results carry no episodes or external ids.
func (t *TMDB) SearchSeries(ctx context.Context, term string) ([]Series, error) {
	q := url.Values{"query": {strings.TrimSpace(term)}, "language": {"en-US"}, "include_adult": {"false"}}
	var r struct {
		Results []tmdbShow `json:"results"`
	}
	if err := t.f.search(ctx, t.base+"search/tv?"+q.Encode(), &r); err != nil {
		return nil, fmt.Errorf("series search %q: %w", term, err)
	}
	out := make([]Series, 0, len(r.Results))
	for _, s := range r.Results {
		out = append(out, mapTMDBShow(s))
	}
	return out, nil
}

// EpisodeGroup is one of a series' alternative episode orders on TMDB.
type EpisodeGroup struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Episodes int    `json:"episodes"`
	Seasons  int    `json:"seasons"`
}

// TMDB's episode group types.
var groupTypes = map[int]string{1: "Original air date", 2: "Absolute", 3: "DVD", 4: "Digital", 5: "Story arc", 6: "Production", 7: "TV"}

// EpisodeGroups lists the series' episode groups.
func (t *TMDB) EpisodeGroups(ctx context.Context, id int) ([]EpisodeGroup, error) {
	var r struct {
		Results []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			Type         int    `json:"type"`
			EpisodeCount int    `json:"episode_count"`
			GroupCount   int    `json:"group_count"`
		} `json:"results"`
	}
	if err := t.f.getJSON(ctx, t.base+"tv/"+strconv.Itoa(id)+"/episode_groups", &r); err != nil {
		return nil, fmt.Errorf("episode groups of tmdb %d: %w", id, err)
	}
	out := []EpisodeGroup{}
	for _, g := range r.Results {
		out = append(out, EpisodeGroup{ID: g.ID, Name: g.Name, Type: cmp.Or(groupTypes[g.Type], "Other"),
			Episodes: g.EpisodeCount, Seasons: g.GroupCount})
	}
	return out, nil
}

// FindByTvdb returns the TMDB id of the series with TVDB id tvdbID.
func (t *TMDB) FindByTvdb(ctx context.Context, tvdbID int) (int, error) {
	var r struct {
		TVResults []struct {
			ID int `json:"id"`
		} `json:"tv_results"`
	}
	if err := t.f.getJSON(ctx, t.base+"find/"+strconv.Itoa(tvdbID)+"?external_source=tvdb_id", &r); err != nil {
		return 0, fmt.Errorf("tvdb %d on tmdb: %w", tvdbID, err)
	}
	if len(r.TVResults) == 0 {
		return 0, fmt.Errorf("tvdb %d on tmdb: %w", tvdbID, ErrNotFound)
	}
	return r.TVResults[0].ID, nil
}
