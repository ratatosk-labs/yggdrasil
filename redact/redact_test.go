package redact

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestErr(t *testing.T) {
	key := "a+b/c"
	cases := []error{
		&url.Error{Op: "Get", URL: "http://x/api?t=search&apikey=" + url.QueryEscape(key), Err: context.Canceled},
		fmt.Errorf("get: %w", &url.Error{Op: "Get", URL: "http://x/api?apikey=" + url.QueryEscape(key), Err: context.Canceled}),
		fmt.Errorf("http://x/getnzb/%s/1: %w", key, context.Canceled), // a key in the path
	}
	for _, c := range cases {
		err := Err(c, key)
		if s := err.Error(); strings.Contains(s, "a+b") || strings.Contains(s, url.QueryEscape(key)) || !errors.Is(err, context.Canceled) {
			t.Errorf("%v", err)
		}
	}
	if Err(nil, key) != nil {
		t.Error("nil")
	}
	plain := errors.New("boom")
	if Err(plain, key) != plain {
		t.Error("an error without secrets is kept as it is")
	}
}
