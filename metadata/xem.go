package metadata

import "slices"

// SceneEpisode is an episode's TVDB and scene numbering.
type SceneEpisode struct {
	ID                                       int64
	Season, Number                           int
	SceneSeason, SceneEpisode, SceneAbsolute *int
	Unverified                               bool
}

// ApplyXem sets scene numbering from XEM mappings (Sonarr
// XemService.PerformUpdate + ExtrapolateMappings). It reports whether the
// series uses scene numbering; when neither it nor the series did, episodes
// are left unchanged.
func ApplyXem(eps []SceneEpisode, mappings []XemMapping, usedSceneNumbering bool) bool {
	if len(mappings) == 0 && !usedSceneNumbering {
		return false
	}
	for i := range eps {
		eps[i].SceneSeason, eps[i].SceneEpisode, eps[i].SceneAbsolute, eps[i].Unverified = nil, nil, nil, false
	}
	find := func(season, number int) *SceneEpisode {
		for i := range eps {
			if eps[i].Season == season && eps[i].Number == number {
				return &eps[i]
			}
		}
		return nil
	}
	for _, m := range mappings {
		e := find(m.Tvdb.Season, m.Tvdb.Episode)
		if e == nil || (m.Scene.Absolute == 0 && m.Scene.Season == 0 && m.Scene.Episode == 0) {
			continue
		}
		e.SceneAbsolute, e.SceneSeason, e.SceneEpisode = ptrInt(m.Scene.Absolute), ptrInt(m.Scene.Season), ptrInt(m.Scene.Episode)
	}
	if slices.ContainsFunc(eps, func(e SceneEpisode) bool { return e.SceneEpisode != nil && *e.SceneSeason != 0 }) {
		extrapolate(eps, mappings)
	}
	return len(mappings) > 0
}

func ptrInt(n int) *int { return &n }

func extrapolate(eps []SceneEpisode, mappings []XemMapping) {
	mappedSeasons := map[int]bool{}
	for _, e := range eps {
		if e.Season != 0 && e.SceneEpisode != nil {
			mappedSeasons[e.Season] = true
		}
	}
	sceneEpisodes := map[int]map[int]bool{}
	firstTvdb := map[int]int{}
	lastScene, lastTvdb := mappings[0].Scene.Season, mappings[0].Tvdb.Season
	for _, m := range mappings {
		if sceneEpisodes[m.Scene.Season] == nil {
			sceneEpisodes[m.Scene.Season] = map[int]bool{}
		}
		sceneEpisodes[m.Scene.Season][m.Scene.Episode] = true
		if f, ok := firstTvdb[m.Tvdb.Season]; !ok || m.Tvdb.Episode < f {
			firstTvdb[m.Tvdb.Season] = m.Tvdb.Episode
		}
		lastScene, lastTvdb = max(lastScene, m.Scene.Season), max(lastTvdb, m.Tvdb.Season)
	}

	for i := range eps {
		e := &eps[i]
		if e.Season == 0 || e.SceneEpisode != nil {
			continue
		}
		if mappedSeasons[e.Season] {
			if firstTvdb[e.Season] <= e.Number || sceneEpisodes[e.Season][e.Number] {
				e.Unverified = true
			}
		} else if lastScene != lastTvdb && e.Season > lastTvdb {
			e.Unverified = true
		}
	}

	for i := range eps {
		e := &eps[i]
		if e.Season == 0 || e.SceneEpisode != nil || e.Season < lastTvdb || !e.Unverified {
			continue
		}
		var season []XemMapping
		for _, m := range mappings {
			if m.Tvdb.Season == e.Season {
				season = append(season, m)
			}
		}
		if slices.ContainsFunc(season, func(m XemMapping) bool { return m.Tvdb.Episode >= e.Number }) {
			continue
		}
		if len(season) > 0 {
			last := lastMax(season, func(m XemMapping) int { return m.Tvdb.Episode })
			var sceneSeason []XemMapping
			for _, m := range mappings {
				if m.Scene.Season == last.Scene.Season {
					sceneSeason = append(sceneSeason, m)
				}
			}
			lastOfScene := lastMax(sceneSeason, func(m XemMapping) int { return m.Scene.Episode })
			if lastOfScene.Tvdb.Season == 0 {
				continue
			}
			offset := e.Number - last.Tvdb.Episode
			e.SceneSeason, e.SceneEpisode = ptrInt(last.Scene.Season), ptrInt(last.Scene.Episode+offset)
			e.SceneAbsolute = ptrInt(last.Scene.Absolute + offset)
		} else if lastTvdb != lastScene {
			e.SceneSeason, e.SceneEpisode = ptrInt(lastScene+e.Season-lastTvdb), ptrInt(e.Number)
		}
	}
}

// lastMax is LINQ OrderBy(key).Last(): the last of the elements with the largest key.
func lastMax(ms []XemMapping, key func(XemMapping) int) XemMapping {
	best := ms[0]
	for _, m := range ms[1:] {
		if key(m) >= key(best) {
			best = m
		}
	}
	return best
}
