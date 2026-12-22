package cache

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestCache(t *testing.T) {
	ctx := context.Background()
	c, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	now := time.Unix(1_800_000_000, 0)
	c.Put(ctx, "a", []byte("1"), now)
	c.Put(ctx, "a", []byte("2"), now) // replaced
	c.Put(ctx, "old", []byte("x"), now.Add(-MaxAge-time.Hour))
	if body, at, ok := c.Get(ctx, "a"); !ok || string(body) != "2" || !at.Equal(now) {
		t.Errorf("get %q %v %v", body, at, ok)
	}
	if _, _, ok := c.Get(ctx, "missing"); ok {
		t.Error("missing key found")
	}
	if n, err := c.Prune(ctx, now); err != nil || n != 1 {
		t.Errorf("prune %d %v", n, err)
	}
	if _, _, ok := c.Get(ctx, "old"); ok {
		t.Error("old answer kept")
	}
}
