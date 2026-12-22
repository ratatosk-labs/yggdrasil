package metadata

import "testing"

// Only the keys the caller gives are used: nothing is built in.
func TestKeys(t *testing.T) {
	if k := tmdbKey(nil); k != "" {
		t.Errorf("no key: %q", k)
	}
	if k := tmdbKey(func() string { return "own" }); k != "own" {
		t.Errorf("tmdb own: %q", k)
	}
	if k, pin := tvdbCred(func() (string, string) { return "own", "1234" }); k != "own" || pin != "1234" {
		t.Errorf("tvdb own: %q %q", k, pin)
	}
	if NewTVDB(nil, nil, "test", func() (string, string) { return "", "" }, "").On() {
		t.Error("TheTVDB is on without a key")
	}
	if NewTMDB(nil, nil, "test", nil, "").On() {
		t.Error("TMDB is on without a key")
	}
}
