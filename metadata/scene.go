package metadata

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// SceneMapping is an alternative series title used by releases (Sonarr
// SceneMapping), from Sonarr's services or TheXEM.
type SceneMapping struct {
	MappingID   string `json:"mappingId"`
	Title       string `json:"title"`
	SearchTerm  string `json:"searchTitle"`
	TvdbID      int    `json:"tvdbId"`
	Season      *int   `json:"season"` // TVDB season, -1 or nil: any
	SceneSeason *int   `json:"sceneSeasonNumber"`
	SceneOrigin string `json:"sceneOrigin"`
	Comment     string `json:"comment"`
	FilterRegex string `json:"filterRegex"`
	Type        string `json:"-"` // "XemService"
}

// SeasonOr returns the mapping's TVDB season, or def when unset or negative.
func (m *SceneMapping) SeasonOr(def int) int {
	if m.Season == nil || *m.Season < 0 {
		return def
	}
	return *m.Season
}

// SceneSeasonOr returns the mapping's scene season, or def when unset or negative.
func (m *SceneMapping) SceneSeasonOr(def int) int {
	if m.SceneSeason == nil || *m.SceneSeason < 0 {
		return def
	}
	return *m.SceneSeason
}

// SceneSource fetches TheXEM's scene names and numbering, keyed by TVDB id.
// Sonarr's scene-mapping list (services.sonarr.tv) is not used: no Servarr
// services.
type SceneSource struct {
	f       *fetcher
	xemBase string
}

func NewSceneSource(client *http.Client, cache Cache, userAgent, xemBase string) *SceneSource {
	if xemBase == "" {
		xemBase = "https://thexem.info/map/"
	}
	return &SceneSource{
		f: &fetcher{client: client, cache: cache, ttl: 24 * time.Hour, now: time.Now,
			headers: map[string]string{"User-Agent": userAgent}},
		xemBase: xemBase,
	}
}

// Names fetches XEM's scene names.
func (s *SceneSource) Names(ctx context.Context) ([]*SceneMapping, error) {
	return s.xemNames(ctx)
}

type xemResult[T any] struct {
	Result  string `json:"result"`
	Data    T      `json:"data"`
	Message string `json:"message"`
}

func (r *xemResult[T]) failed() error {
	if strings.EqualFold(r.Result, "failure") && !strings.Contains(r.Message, "no single connection") &&
		!strings.Contains(r.Message, "no show with the tvdb_id") {
		return fmt.Errorf("xem: %s", r.Message)
	}
	return nil
}

func (s *SceneSource) xemNames(ctx context.Context) ([]*SceneMapping, error) {
	var r xemResult[map[string][]map[string]any]
	if err := s.f.getJSON(ctx, s.xemBase+"allNames?origin=tvdb&seasonNumbers=true", &r); err != nil {
		return nil, fmt.Errorf("xem names: %w", err)
	}
	if err := r.failed(); err != nil {
		return nil, err
	}
	var out []*SceneMapping
	for key, names := range r.Data {
		tvdb, err := strconv.Atoi(key)
		if err != nil {
			continue
		}
		for _, name := range names {
			for title, v := range name {
				f, ok := v.(float64)
				if !ok || f != float64(int(f)) {
					continue
				}
				season := int(f)
				if tvdb == 79151 && season > 1 { // upstream hack for Fate/Zero
					continue
				}
				out = append(out, &SceneMapping{
					MappingID: fmt.Sprintf("x-%d_S%d_%s", tvdb, season, strings.ReplaceAll(title, " ", "_")),
					Title:     title, SearchTerm: title, SceneSeason: &season, TvdbID: tvdb, Type: "XemService",
				})
			}
		}
	}
	slices.SortFunc(out, func(a, b *SceneMapping) int { return strings.Compare(a.MappingID, b.MappingID) })
	return out, nil
}

// XemShows returns the TVDB ids TheXEM has mappings for.
// Check asks TheXEM for its show list, past the cache: does it answer?
func (s *SceneSource) Check(ctx context.Context) error {
	var r xemResult[[]string]
	if err := s.f.search(ctx, s.xemBase+"havemap?origin=tvdb", &r); err != nil {
		return fmt.Errorf("xem: %w", err)
	}
	return r.failed()
}

func (s *SceneSource) XemShows(ctx context.Context) (map[int]bool, error) {
	var r xemResult[[]string]
	if err := s.f.getJSON(ctx, s.xemBase+"havemap?origin=tvdb", &r); err != nil {
		return nil, fmt.Errorf("xem havemap: %w", err)
	}
	if err := r.failed(); err != nil {
		return nil, err
	}
	out := map[int]bool{}
	for _, d := range r.Data {
		if n, err := strconv.Atoi(d); err == nil && n > 0 {
			out[n] = true
		}
	}
	return out, nil
}

// XemNumber is one side of a XEM mapping.
type XemNumber struct {
	Season   int `json:"season"`
	Episode  int `json:"episode"`
	Absolute int `json:"absolute"`
}

type XemMapping struct {
	Scene *XemNumber `json:"scene"`
	Tvdb  XemNumber  `json:"tvdb"`
}

// XemMappings fetches a series' TVDB ↔ scene numbering.
func (s *SceneSource) XemMappings(ctx context.Context, tvdbID int) ([]XemMapping, error) {
	all, err := s.xemAll(ctx, tvdbID)
	if err != nil {
		return nil, err
	}
	var out []XemMapping
	for _, m := range all {
		if m.Scene != nil {
			out = append(out, m)
		}
	}
	return out, nil
}

// XemTvdbNumbers lists every episode XEM knows of the series, in TVDB
// numbering (season, episode, absolute), whether scene-mapped or not: a TMDB
// series is compared with it. The same request as XemMappings.
func (s *SceneSource) XemTvdbNumbers(ctx context.Context, tvdbID int) ([]XemNumber, error) {
	all, err := s.xemAll(ctx, tvdbID)
	if err != nil {
		return nil, err
	}
	out := make([]XemNumber, 0, len(all))
	for _, m := range all {
		out = append(out, m.Tvdb)
	}
	return out, nil
}

func (s *SceneSource) xemAll(ctx context.Context, tvdbID int) ([]XemMapping, error) {
	var r xemResult[[]XemMapping]
	if err := s.f.getJSON(ctx, fmt.Sprintf("%sall?id=%d&origin=tvdb", s.xemBase, tvdbID), &r); err != nil {
		return nil, fmt.Errorf("xem %d: %w", tvdbID, err)
	}
	if err := r.failed(); err != nil {
		return nil, err
	}
	return r.Data, nil
}
