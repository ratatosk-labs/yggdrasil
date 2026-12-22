package metadata

// tmdbKey is the caller's TMDB key, "" when none.
func tmdbKey(own func() string) string {
	if own == nil {
		return ""
	}
	return own()
}

// tvdbCred is the caller's TheTVDB key and PIN, "" when none.
func tvdbCred(own func() (key, pin string)) (key, pin string) {
	if own == nil {
		return "", ""
	}
	return own()
}
