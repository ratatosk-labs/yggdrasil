// Package cache keeps the services' answers in SQLite, shared by every
// client of the server.
package cache

import (
	"context"
	"database/sql"
	"time"

	_ "modernc.org/sqlite"
)

// MaxAge is how long an answer may be kept at all: TMDB's terms allow
// caching its data for up to six months.
const MaxAge = 180 * 24 * time.Hour

type Cache struct{ db *sql.DB }

func Open(path string) (*Cache, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS cache (
		key        TEXT PRIMARY KEY,
		fetched_at INTEGER NOT NULL,
		body       BLOB NOT NULL)`); err != nil {
		db.Close()
		return nil, err
	}
	return &Cache{db}, nil
}

func (c *Cache) Close() error { return c.db.Close() }

// Ping reads the database: is the cache usable?
func (c *Cache) Ping(ctx context.Context) error {
	var n int
	return c.db.QueryRowContext(ctx, `SELECT count(*) FROM cache LIMIT 1`).Scan(&n)
}

func (c *Cache) Get(ctx context.Context, key string) ([]byte, time.Time, bool) {
	var body []byte
	var at int64
	if err := c.db.QueryRowContext(ctx, `SELECT body, fetched_at FROM cache WHERE key = ?`, key).Scan(&body, &at); err != nil {
		return nil, time.Time{}, false
	}
	return body, time.Unix(at, 0), true
}

func (c *Cache) Put(ctx context.Context, key string, body []byte, fetched time.Time) {
	_, _ = c.db.ExecContext(ctx, `INSERT INTO cache (key, fetched_at, body) VALUES (?, ?, ?)
		ON CONFLICT (key) DO UPDATE SET fetched_at = excluded.fetched_at, body = excluded.body`, key, fetched.Unix(), body)
}

// Prune drops answers older than MaxAge; it returns how many.
func (c *Cache) Prune(ctx context.Context, now time.Time) (int64, error) {
	res, err := c.db.ExecContext(ctx, `DELETE FROM cache WHERE fetched_at < ?`, now.Add(-MaxAge).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
