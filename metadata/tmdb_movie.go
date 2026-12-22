package metadata

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type tmdbMovie struct {
	ID               int    `json:"id"`
	ImdbID           string `json:"imdb_id"`
	Title            string `json:"title"`
	OriginalTitle    string `json:"original_title"`
	OriginalLanguage string `json:"original_language"`
	Status           string `json:"status"`
	ReleaseDate      string `json:"release_date"`
	Runtime          int    `json:"runtime"`
	Overview         string `json:"overview"`
	PosterPath       string `json:"poster_path"`
	ReleaseDates     struct {
		Results []struct {
			Country string `json:"iso_3166_1"`
			Dates   []struct {
				Date string `json:"release_date"`
				Type int    `json:"type"`
			} `json:"release_dates"`
		} `json:"results"`
	} `json:"release_dates"`
	AlternativeTitles struct {
		Titles []struct {
			Title string `json:"title"`
		} `json:"titles"`
	} `json:"alternative_titles"`
}

// TMDB's release types.
const (
	releaseLimited    = 2
	releaseTheatrical = 3
	releaseDigital    = 4
	releasePhysical   = 5
)

// Movie reads a movie with its release dates: per type, the earliest in any
// country. Cinema is the theatrical release, else the limited one.
func (t *TMDB) Movie(ctx context.Context, tmdbID int) (*Movie, error) {
	var r tmdbMovie
	if err := t.f.getJSON(ctx, t.base+"movie/"+strconv.Itoa(tmdbID)+"?language=en-US&append_to_response=release_dates,alternative_titles", &r); err != nil {
		return nil, fmt.Errorf("movie %d: %w", tmdbID, err)
	}
	m := mapTMDBMovie(r)
	earliest := map[int]string{}
	for _, c := range r.ReleaseDates.Results {
		for _, d := range c.Dates {
			if day := date(d.Date); day != "" && (earliest[d.Type] == "" || day < earliest[d.Type]) {
				earliest[d.Type] = day
			}
		}
	}
	m.CinemaRelease = earliest[releaseTheatrical]
	if m.CinemaRelease == "" {
		m.CinemaRelease = earliest[releaseLimited]
	}
	m.DigitalRelease, m.PhysicalRelease = earliest[releaseDigital], earliest[releasePhysical]
	for _, a := range r.AlternativeTitles.Titles {
		if a.Title != m.Title && !contains(m.AlternativeTitles, a.Title) {
			m.AlternativeTitles = append(m.AlternativeTitles, a.Title)
		}
	}
	return &m, nil
}

// titleYear is a search term ending in a year in brackets: "Heat (1995)".
var titleYear = regexp.MustCompile(`^(.*\S)\s*[(\[]((?:18|19|20)\d\d)[)\]]$`)

// SearchMovies searches TMDB by title; "Title (Year)" searches for the title
// in that year, as Radarr does.
func (t *TMDB) SearchMovies(ctx context.Context, term string) ([]Movie, error) {
	q := url.Values{"query": {strings.TrimSpace(term)}, "language": {"en-US"}, "include_adult": {"false"}}
	if m := titleYear.FindStringSubmatch(strings.TrimSpace(term)); m != nil {
		q.Set("query", m[1])
		q.Set("year", m[2])
	}
	var r struct {
		Results []tmdbMovie `json:"results"`
	}
	if err := t.f.search(ctx, t.base+"search/movie?"+q.Encode(), &r); err != nil {
		return nil, fmt.Errorf("movie search %q: %w", term, err)
	}
	out := make([]Movie, 0, len(r.Results))
	for _, m := range r.Results {
		out = append(out, mapTMDBMovie(m))
	}
	return out, nil
}

func mapTMDBMovie(r tmdbMovie) Movie {
	m := Movie{
		TmdbID: r.ID, ImdbID: r.ImdbID, Title: r.Title, OriginalTitle: r.OriginalTitle, SortTitle: SortTitle(r.Title),
		Status: strings.ToLower(r.Status), Year: year(r.ReleaseDate), Runtime: r.Runtime, Overview: r.Overview,
	}
	if r.PosterPath != "" {
		m.Poster = "https://image.tmdb.org/t/p/w500" + r.PosterPath
	}
	if r.OriginalLanguage != "" {
		m.OriginalLanguage = r.OriginalLanguage
	}
	if m.OriginalTitle != "" && m.OriginalTitle != m.Title {
		m.AlternativeTitles = append(m.AlternativeTitles, m.OriginalTitle)
	}
	return m
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func date(ts string) string {
	if len(ts) < 10 {
		return ""
	}
	return ts[:10]
}
