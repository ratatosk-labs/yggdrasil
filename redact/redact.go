// Package redact keeps secrets out of error messages.
package redact

import (
	"errors"
	"net/url"
	"strings"
)

// Err drops the query, where keys travel, from a failed request's URL and
// hides the secrets anywhere in err's message (also query-escaped). The
// result still unwraps to err, so errors.Is sees a cancelled request.
func Err(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if u, perr := url.Parse(ue.URL); perr == nil {
			u.RawQuery = ""
			ue.URL = u.String()
		}
	}
	msg := err.Error()
	for _, s := range secrets {
		if s != "" {
			msg = strings.NewReplacer(s, "***", url.QueryEscape(s), "***").Replace(msg)
		}
	}
	if msg == err.Error() {
		return err
	}
	return &hidden{msg, err}
}

type hidden struct {
	msg string
	err error
}

func (h *hidden) Error() string { return h.msg }
func (h *hidden) Unwrap() error { return h.err }
