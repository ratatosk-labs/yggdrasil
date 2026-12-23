package metadata

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// TVDB reads series from TheTVDB's v4 API in its "official" (aired) order.
// It needs the user's key, and their subscriber PIN for a user-supported key.
type TVDB struct {
	f      *fetcher
	base   string
	client *http.Client
	cred   func() (key, pin string)

	mu       sync.Mutex
	token    string
	tokenFor string // the key+pin it was issued for
	tokenAt  time.Time
}

// NewTVDB creates a client; base defaults to TheTVDB's API.
func NewTVDB(client *http.Client, cache Cache, userAgent string, cred func() (key, pin string), base string) *TVDB {
	t := &TVDB{base: cmp.Or(base, "https://api4.thetvdb.com/v4/"), client: client, cred: cred}
	t.f = &fetcher{client: client, cache: cache, ttl: 12 * time.Hour, now: time.Now,
		headers: map[string]string{"User-Agent": userAgent}, auth: t.auth, reauth: t.dropToken}
	return t
}

// dropToken forgets a token TheTVDB refused, so the next request logs in again.
func (t *TVDB) dropToken() {
	t.mu.Lock()
	t.token = ""
	t.mu.Unlock()
}

// On reports whether a key is set.
func (t *TVDB) On() bool { k, _ := tvdbCred(t.cred); return k != "" }

// auth adds a bearer token.
func (t *TVDB) auth(ctx context.Context, req *http.Request) error {
	tok, err := t.bearer(ctx)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	return nil
}

// bearer is the current token, logging in when there is none for the current
// key or it is older than 25 days (tokens last a month).
func (t *TVDB) bearer(ctx context.Context) (string, error) {
	key, pin := tvdbCred(t.cred)
	if key == "" {
		return "", ErrNoKey
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.token == "" || t.tokenFor != key+"\x00"+pin || time.Since(t.tokenAt) > 25*24*time.Hour {
		tok, err := t.login(ctx, key, pin)
		if err != nil {
			return "", err
		}
		t.token, t.tokenFor, t.tokenAt = tok, key+"\x00"+pin, time.Now()
	}
	return t.token, nil
}

func (t *TVDB) login(ctx context.Context, key, pin string) (string, error) {
	body, _ := json.Marshal(map[string]string{"apikey": key, "pin": pin})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.base+"login", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range t.f.headers {
		req.Header.Set(k, v)
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("tvdb login: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("tvdb login: %s (check the API key and PIN)", resp.Status)
	}
	var r struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || r.Data.Token == "" {
		return "", fmt.Errorf("tvdb login: no token in the answer")
	}
	return r.Data.Token, nil
}

// Check logs in with the current key, unless a token it got still holds.
func (t *TVDB) Check(ctx context.Context) error {
	_, err := t.bearer(ctx)
	return err
}

type tvdbSeries struct {
	ID               int    `json:"id"`
	Name             string `json:"name"`
	OriginalLanguage string `json:"originalLanguage"`
	FirstAired       string `json:"firstAired"`
	AverageRuntime   int    `json:"averageRuntime"`
	Overview         string `json:"overview"`
	Image            string `json:"image"`
	Status           struct {
		Name string `json:"name"`
	} `json:"status"`
	OriginalNetwork struct {
		Name string `json:"name"`
	} `json:"originalNetwork"`
	Genres []struct {
		Name string `json:"name"`
	} `json:"genres"`
	Aliases []struct {
		Name string `json:"name"`
	} `json:"aliases"`
	RemoteIDs []struct {
		ID         string `json:"id"`
		SourceName string `json:"sourceName"`
	} `json:"remoteIds"`
	Translations struct {
		NameTranslations []struct {
			Name      string `json:"name"`
			Language  string `json:"language"`
			IsAlias   bool   `json:"isAlias"`
			IsPrimary bool   `json:"isPrimary"`
		} `json:"nameTranslations"`
		OverviewTranslations []struct {
			Overview string `json:"overview"`
			Language string `json:"language"`
		} `json:"overviewTranslations"`
	} `json:"translations"`
}

type tvdbEpisode struct {
	ID             int    `json:"id"`
	SeasonNumber   int    `json:"seasonNumber"`
	Number         int    `json:"number"`
	AbsoluteNumber int    `json:"absoluteNumber"`
	Name           string `json:"name"`
	Aired          string `json:"aired"`
	Runtime        int    `json:"runtime"`
}

// Series reads a series with its episodes in English where translated.
func (t *TVDB) Series(ctx context.Context, id int) (*Series, error) {
	var r struct {
		Data tvdbSeries `json:"data"`
	}
	sid := strconv.Itoa(id)
	if err := t.f.getJSON(ctx, t.base+"series/"+sid+"/extended?meta=translations&short=true", &r); err != nil {
		return nil, fmt.Errorf("series tvdb %d: %w", id, err)
	}
	s := mapTVDBSeries(r.Data)
	seasons := map[int]bool{}
	for page := range 100 {
		var p struct {
			Data struct {
				Episodes []tvdbEpisode `json:"episodes"`
			} `json:"data"`
			Links struct {
				Next *string `json:"next"`
			} `json:"links"`
		}
		if err := t.f.getJSON(ctx, t.base+"series/"+sid+"/episodes/official/eng?page="+strconv.Itoa(page), &p); err != nil {
			return nil, fmt.Errorf("episodes of tvdb %d: %w", id, err)
		}
		for _, e := range p.Data.Episodes {
			s.Episodes = append(s.Episodes, Episode{TvdbID: e.ID, Season: e.SeasonNumber, Number: e.Number,
				Absolute: e.AbsoluteNumber, Title: e.Name, AirDate: e.Aired, AirDateUTC: airDateUTC(e.Aired), Runtime: e.Runtime})
			if !seasons[e.SeasonNumber] {
				seasons[e.SeasonNumber] = true
				s.Seasons = append(s.Seasons, e.SeasonNumber)
			}
		}
		if p.Links.Next == nil || *p.Links.Next == "" || len(p.Data.Episodes) == 0 {
			break
		}
	}
	return &s, nil
}

func mapTVDBSeries(r tvdbSeries) Series {
	s := Series{TvdbID: r.ID, Title: r.Name, OriginalTitle: r.Name, Year: year(r.FirstAired), Overview: r.Overview,
		Status: strings.ToLower(r.Status.Name), Runtime: r.AverageRuntime, Network: r.OriginalNetwork.Name, Poster: r.Image}
	s.Title = englishName(r)
	for _, o := range r.Translations.OverviewTranslations {
		if o.Language == "eng" && o.Overview != "" {
			s.Overview = o.Overview
		}
	}
	s.SortTitle = SortTitle(s.Title)
	if r.OriginalLanguage != "" {
		s.OriginalLanguage = r.OriginalLanguage
	}
	for _, g := range r.Genres {
		s.Genres = append(s.Genres, g.Name)
	}
	for _, a := range r.Aliases {
		s.AlternativeTitles = append(s.AlternativeTitles, a.Name)
	}
	for _, rid := range r.RemoteIDs {
		switch {
		case strings.EqualFold(rid.SourceName, "IMDB"):
			s.ImdbID = rid.ID
		case strings.Contains(strings.ToLower(rid.SourceName), "themoviedb"):
			s.TmdbID, _ = strconv.Atoi(rid.ID)
		}
	}
	return s
}

// englishName is a series' English name: its own name when it is English, else
// its primary English translation. Aliases are listed among the translations
// too (81189 has "Breaking Bad: Original Minisodes") and are never used.
func englishName(r tvdbSeries) string {
	if r.OriginalLanguage == "eng" && r.Name != "" {
		return r.Name
	}
	name := ""
	for _, n := range r.Translations.NameTranslations {
		if n.Language != "eng" || n.Name == "" || n.IsAlias {
			continue
		}
		if n.IsPrimary {
			return n.Name
		}
		if name == "" {
			name = n.Name
		}
	}
	return cmp.Or(name, r.Name)
}

// SearchSeries searches TheTVDB by title.
func (t *TVDB) SearchSeries(ctx context.Context, term string) ([]Series, error) {
	q := url.Values{"query": {strings.TrimSpace(term)}, "type": {"series"}, "limit": {"20"}}
	var r struct {
		Data []struct {
			TvdbID       string            `json:"tvdb_id"`
			Name         string            `json:"name"`
			Year         string            `json:"year"`
			Overview     string            `json:"overview"`
			ImageURL     string            `json:"image_url"`
			Status       string            `json:"status"`
			Network      string            `json:"network"`
			Genres       []string          `json:"genres"`
			Translations map[string]string `json:"translations"`
			Overviews    map[string]string `json:"overviews"`
		} `json:"data"`
	}
	if err := t.f.search(ctx, t.base+"search?"+q.Encode(), &r); err != nil {
		return nil, fmt.Errorf("series search %q: %w", term, err)
	}
	out := make([]Series, 0, len(r.Data))
	for _, d := range r.Data {
		id, _ := strconv.Atoi(d.TvdbID)
		if id == 0 {
			continue
		}
		s := Series{TvdbID: id, Title: cmp.Or(d.Translations["eng"], d.Name), Overview: cmp.Or(d.Overviews["eng"], d.Overview),
			Poster: d.ImageURL, Status: strings.ToLower(d.Status), Network: d.Network, Genres: d.Genres}
		s.Year, _ = strconv.Atoi(d.Year)
		s.SortTitle = SortTitle(s.Title)
		out = append(out, s)
	}
	t.addRecords(ctx, out)
	return out, nil
}

// addRecords fills genres and other ids from each series record: search
// results no longer carry them. A record that fails to load leaves its
// result as it is.
func (t *TVDB) addRecords(ctx context.Context, out []Series) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range out {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			var r struct {
				Data tvdbSeries `json:"data"`
			}
			if t.f.getJSON(ctx, t.base+"series/"+strconv.Itoa(out[i].TvdbID)+"/extended?meta=translations&short=true", &r) == nil {
				m := mapTVDBSeries(r.Data)
				s := &out[i]
				s.Genres = m.Genres
				s.TmdbID, s.ImdbID = cmp.Or(s.TmdbID, m.TmdbID), cmp.Or(s.ImdbID, m.ImdbID)
				s.OriginalLanguage = cmp.Or(s.OriginalLanguage, m.OriginalLanguage)
			}
		})
	}
	wg.Wait()
}
