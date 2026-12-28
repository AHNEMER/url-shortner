package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

func TestL1HitServesWithoutRedisOrPostgres(t *testing.T) {
	t.Setenv("CACHE", "on")
	s := openTestStore(t)
	var clicks int
	s.recordClick = func(string) { clicks++ }
	srv := newTestServer(t, s)
	ctx := context.Background()

	code := "l1h" + uuid.NewString()[:3]
	original := "https://example.com/l1-" + uuid.NewString()
	if _, err := s.db.Exec(ctx, `
		INSERT INTO links (code, url)
		VALUES ($1, $2)
	`, code, original); err != nil {
		t.Fatalf("insert link: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM links WHERE code = $1`, code)
		_ = s.cache.Del(context.Background(), cacheKey(code)).Err()
	})
	_ = s.cache.Del(ctx, cacheKey(code)).Err()

	client := noFollowClient()
	res, err := client.Get(srv.URL + "/" + code)
	if err != nil {
		t.Fatalf("first get: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("first status %d, want 302", res.StatusCode)
	}
	if loc := res.Header.Get("Location"); loc != original {
		t.Fatalf("first location %q, want %q", loc, original)
	}

	s.l1.Wait()
	if _, err := s.db.Exec(ctx, `DELETE FROM links WHERE code = $1`, code); err != nil {
		t.Fatalf("delete link: %v", err)
	}
	if err := s.cache.Del(ctx, cacheKey(code)).Err(); err != nil {
		t.Fatalf("delete redis key: %v", err)
	}

	res, err = client.Get(srv.URL + "/" + code)
	if err != nil {
		t.Fatalf("l1 get: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("l1 status %d, want 302", res.StatusCode)
	}
	if loc := res.Header.Get("Location"); loc != original {
		t.Fatalf("l1 location %q, want %q", loc, original)
	}
	if clicks != 2 {
		t.Fatalf("clicks %d, want 2 so an L1 hit still publishes", clicks)
	}
}

func TestCacheOffSkipsL1(t *testing.T) {
	t.Setenv("CACHE", "off")
	s := openTestStore(t)
	srv := newTestServer(t, s)
	ctx := context.Background()

	code := "off" + uuid.NewString()[:3]
	original := "https://example.com/off-" + uuid.NewString()
	if _, err := s.db.Exec(ctx, `
		INSERT INTO links (code, url)
		VALUES ($1, $2)
	`, code, original); err != nil {
		t.Fatalf("insert link: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM links WHERE code = $1`, code)
		_ = s.cache.Del(context.Background(), cacheKey(code)).Err()
	})
	_ = s.cache.Del(ctx, cacheKey(code)).Err()

	client := noFollowClient()
	res, err := client.Get(srv.URL + "/" + code)
	if err != nil {
		t.Fatalf("first get: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("first status %d, want 302", res.StatusCode)
	}

	s.l1.Wait()
	if _, ok := s.l1.Get(code); ok {
		t.Fatal("CACHE=off stored the link in L1")
	}
	if n, err := s.cache.Exists(ctx, cacheKey(code)).Result(); err != nil {
		t.Fatalf("redis exists: %v", err)
	} else if n != 0 {
		t.Fatal("CACHE=off stored the link in Redis")
	}

	if _, err := s.db.Exec(ctx, `DELETE FROM links WHERE code = $1`, code); err != nil {
		t.Fatalf("delete link: %v", err)
	}
	res, err = client.Get(srv.URL + "/" + code)
	if err != nil {
		t.Fatalf("second get: %v", err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("CACHE=off second status %d, want 404", res.StatusCode)
	}
}

func TestExpiredLinkReturns404(t *testing.T) {
	s := openTestStore(t)
	srv := newTestServer(t, s)
	ctx := context.Background()

	code := "exp" + uuid.NewString()[:3]
	original := "https://example.com/expired-" + uuid.NewString()
	if _, err := s.db.Exec(ctx, `
		INSERT INTO links (code, url, expires_at)
		VALUES ($1, $2, now() - interval '1 minute')
	`, code, original); err != nil {
		t.Fatalf("insert expired link: %v", err)
	}
	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `DELETE FROM links WHERE code = $1`, code)
		_ = s.cache.Del(context.Background(), cacheKey(code)).Err()
	})
	_ = s.cache.Del(ctx, cacheKey(code)).Err()

	client := noFollowClient()
	res, err := client.Get(srv.URL + "/" + code)
	if err != nil {
		t.Fatalf("get expired link: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("expired link status %d, want 404", res.StatusCode)
	}
}

func TestCacheDuration(t *testing.T) {
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	if got := cacheDuration(nil, now); got != time.Hour {
		t.Fatalf("permanent ttl %s, want 1h", got)
	}
	short := now.Add(10 * time.Minute)
	if got := cacheDuration(&short, now); got != 10*time.Minute {
		t.Fatalf("short expiry ttl %s, want 10m", got)
	}
	long := now.Add(3 * time.Hour)
	if got := cacheDuration(&long, now); got != time.Hour {
		t.Fatalf("long expiry ttl %s, want 1h", got)
	}
}

func openTestStore(t *testing.T) *store {
	t.Helper()
	loadDotEnv(".env")
	loadDotEnv("../../.env")

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is required for redirector tests")
	}
	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect database: %v", err)
	}
	t.Cleanup(db.Close)
	if err := db.Ping(ctx); err != nil {
		t.Fatalf("ping database: %v", err)
	}
	if _, err := db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS links (
		  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		  code       text NOT NULL UNIQUE,
		  url        text NOT NULL,
		  created_at timestamptz NOT NULL DEFAULT now(),
		  expires_at timestamptz
		)
	`); err != nil {
		t.Fatalf("ensure links table: %v", err)
	}

	opts, err := redis.ParseURL(redisURL)
	if err != nil {
		t.Fatalf("parse REDIS_URL: %v", err)
	}
	cache := redis.NewClient(opts)
	t.Cleanup(func() { _ = cache.Close() })
	if err := cache.Ping(ctx).Err(); err != nil {
		t.Fatalf("ping redis: %v", err)
	}

	l1, err := newL1()
	if err != nil {
		t.Fatalf("l1 cache: %v", err)
	}
	t.Cleanup(l1.Close)

	return &store{db: db, cache: cache, l1: l1}
}

func newTestServer(t *testing.T, s *store) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleRedirect)
	srv := httptest.NewServer(withCORS(mux))
	t.Cleanup(srv.Close)
	return srv
}

func noFollowClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
