// yggdrasil serves ratatosk's metadata (TMDB, TheTVDB, XEM) with its own keys
// and one shared cache.
//
// Environment:
//
//	YGGDRASIL_ADDR          listen address (default :8080)
//	YGGDRASIL_DATA          directory for the cache (default /data)
//	YGGDRASIL_TMDB_API_KEY  TMDB key (required)
//	YGGDRASIL_TVDB_API_KEY  TheTVDB key (none: TheTVDB off)
//	YGGDRASIL_TVDB_PIN      TheTVDB subscriber PIN, when the key needs one
package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ratatosk-labs/yggdrasil/internal/cache"
	"github.com/ratatosk-labs/yggdrasil/internal/server"
	"github.com/ratatosk-labs/yggdrasil/metadata"
)

var version = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if err := run(); err != nil {
		slog.Error("yggdrasil", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dir := cmp.Or(os.Getenv("YGGDRASIL_DATA"), "/data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	c, err := cache.Open(filepath.Join(dir, "cache.db"))
	if err != nil {
		return err
	}
	defer c.Close()

	ua := "yggdrasil/" + version
	client := &http.Client{Timeout: 2 * time.Minute}
	tmdbKey, tvdbKey, tvdbPIN := os.Getenv("YGGDRASIL_TMDB_API_KEY"), os.Getenv("YGGDRASIL_TVDB_API_KEY"), os.Getenv("YGGDRASIL_TVDB_PIN")
	srv := &server.Server{
		TMDB:   metadata.NewTMDB(client, c, ua, func() string { return tmdbKey }, ""),
		TVDB:   metadata.NewTVDB(client, c, ua, func() (string, string) { return tvdbKey, tvdbPIN }, ""),
		Scenes: metadata.NewSceneSource(client, c, ua, ""),
		Cache:  c,
	}
	if !srv.TMDB.On() {
		slog.Warn("no TMDB key: set YGGDRASIL_TMDB_API_KEY")
	}

	go prune(ctx, c)

	addr := cmp.Or(os.Getenv("YGGDRASIL_ADDR"), ":8080")
	hs := &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		hs.Shutdown(shut)
	}()
	slog.Info("listening", "addr", addr, "version", version, "tmdb", srv.TMDB.On(), "tvdb", srv.TVDB.On())
	if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// prune drops cached answers older than TMDB's terms allow, daily.
func prune(ctx context.Context, c *cache.Cache) {
	for {
		if n, err := c.Prune(ctx, time.Now()); err != nil {
			slog.Warn("pruning the cache", "err", err)
		} else if n > 0 {
			slog.Info("pruned the cache", "answers", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}
