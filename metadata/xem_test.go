package metadata

import (
	"fmt"
	"slices"
	"testing"
)

// Ports of Sonarr XemServiceFixture.

func xemEpisodes() []SceneEpisode {
	var eps []SceneEpisode
	for _, se := range [][2]int{{1, 1}, {1, 2}, {2, 1}, {2, 2}, {2, 3}, {2, 4}, {2, 5}, {3, 1}, {3, 2}} {
		eps = append(eps, SceneEpisode{ID: int64(len(eps) + 1), Season: se[0], Number: se[1]})
	}
	return eps
}

func xm(sa, ss, se, ta, ts, te int) XemMapping {
	return XemMapping{Scene: &XemNumber{Season: ss, Episode: se, Absolute: sa}, Tvdb: XemNumber{Season: ts, Episode: te, Absolute: ta}}
}

func givenTvdbMappings() []XemMapping {
	return []XemMapping{
		xm(1, 1, 1, 1, 1, 1), xm(2, 1, 2, 2, 1, 2), xm(3, 2, 1, 3, 2, 1), xm(4, 2, 2, 4, 2, 2),
		xm(5, 2, 3, 5, 2, 3), xm(6, 3, 1, 6, 2, 4), xm(7, 3, 2, 7, 2, 5),
	}
}

func without(ms []XemMapping, drop func(XemMapping) bool) []XemMapping {
	return slices.DeleteFunc(slices.Clone(ms), drop)
}

func ep(eps []SceneEpisode, s, n int) SceneEpisode {
	for _, e := range eps {
		if e.Season == s && e.Number == n {
			return e
		}
	}
	panic("no episode")
}

func scene(e SceneEpisode) string {
	if e.SceneSeason == nil {
		return "-"
	}
	return fmt.Sprintf("%dx%d", *e.SceneSeason, *e.SceneEpisode)
}

func TestApplyXem(t *testing.T) {
	tests := []struct {
		name       string
		mappings   []XemMapping
		s, n       int
		unverified bool
		scene      string
	}{
		{"flag unknown future episodes if existing season is mapped",
			without(givenTvdbMappings(), func(m XemMapping) bool { return m.Tvdb.Season == 2 && m.Tvdb.Episode == 5 }), 2, 5, true, "3x2"},
		{"flag unknown future season if future season is shifted", givenTvdbMappings(), 3, 1, true, "4x1"},
		{"not flag unknown future season if not shifted",
			without(givenTvdbMappings(), func(m XemMapping) bool { return m.Scene.Season == 3 }), 3, 1, false, "-"},
		{"not flag past episodes if not causing overlaps",
			without(givenTvdbMappings(), func(m XemMapping) bool { return m.Scene.Season == 2 }), 2, 1, false, "-"},
		{"extrapolate shifted future seasons", givenTvdbMappings(), 3, 2, true, "4x2"},
		{"not extrapolate matching future seasons",
			without(givenTvdbMappings(), func(m XemMapping) bool { return m.Scene.Season != 1 }), 3, 2, false, "-"},
	}
	for _, tt := range tests {
		eps := xemEpisodes()
		ApplyXem(eps, tt.mappings, false)
		e := ep(eps, tt.s, tt.n)
		if e.Unverified != tt.unverified || scene(e) != tt.scene {
			t.Errorf("%s: %dx%d unverified %v scene %s", tt.name, tt.s, tt.n, e.Unverified, scene(e))
		}
	}

	t.Run("flag past episodes if causing overlap", func(t *testing.T) {
		ms := without(givenTvdbMappings(), func(m XemMapping) bool { return m.Scene.Season == 2 && m.Tvdb.Episode <= 1 })
		for i := range ms {
			if ms[i].Scene.Season == 2 && ms[i].Scene.Episode == 2 {
				ms[i].Scene.Episode = 1
				break
			}
		}
		eps := xemEpisodes()
		ApplyXem(eps, ms, false)
		if !ep(eps, 2, 1).Unverified {
			t.Error("2x01 not flagged")
		}
	})
	t.Run("not extrapolate season with specials", func(t *testing.T) {
		ms := givenTvdbMappings()
		ms[6].Tvdb.Season, ms[6].Tvdb.Episode = 0, 1
		eps := xemEpisodes()
		ApplyXem(eps, ms, false)
		if e := ep(eps, 2, 5); !e.Unverified || scene(e) != "-" {
			t.Errorf("2x05: %v %s", e.Unverified, scene(e))
		}
	})
	t.Run("extrapolate season with shifted episodes", func(t *testing.T) {
		ms := without(givenTvdbMappings(), func(m XemMapping) bool { return m.Tvdb.Season == 2 && m.Tvdb.Episode == 5 })
		for i := range ms {
			if ms[i].Tvdb.Season == 2 && ms[i].Tvdb.Episode == 4 {
				ms[i].Scene.Season, ms[i].Scene.Episode = 2, 3
			}
		}
		eps := xemEpisodes()
		ApplyXem(eps, ms, false)
		if e := ep(eps, 2, 5); !e.Unverified || scene(e) != "2x4" {
			t.Errorf("2x05: %v %s", e.Unverified, scene(e))
		}
	})
	t.Run("skip all-zero scene information", func(t *testing.T) {
		eps := xemEpisodes()
		ApplyXem(eps, append(givenTvdbMappings(), xm(0, 0, 0, 8, 3, 1), xm(0, 0, 0, 9, 3, 2)), false)
		for _, e := range eps {
			if e.SceneSeason != nil && *e.SceneSeason == 0 && *e.SceneEpisode == 0 {
				t.Errorf("%dx%d mapped to 0x0", e.Season, e.Number)
			}
		}
	})
	t.Run("clear numbering removed from thexem", func(t *testing.T) {
		eps := xemEpisodes()
		ApplyXem(eps, givenTvdbMappings(), false)
		if used := ApplyXem(eps, nil, true); used || scene(eps[0]) != "-" {
			t.Errorf("not cleared: used %v %s", used, scene(eps[0]))
		}
		if used := ApplyXem(eps, nil, false); used {
			t.Error("unmapped series uses scene numbering")
		}
	})
}
