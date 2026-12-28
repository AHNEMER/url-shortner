package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

func TestConcurrentSameURLReturnsOneCode(t *testing.T) {
	s := openTestStore(t)
	srv := newTestServer(t, s)
	original := "https://example.com/concurrent-" + uuid.NewString()

	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `
			DELETE FROM outbox
			WHERE payload->>'code' IN (SELECT code FROM links WHERE url = $1)
		`, original)
		_, _ = s.db.Exec(context.Background(), `DELETE FROM links WHERE url = $1`, original)
	})

	const workers = 12
	codes := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			defer wg.Done()
			body, _ := json.Marshal(map[string]string{"url": original})
			res, err := http.Post(srv.URL+"/api/shorten", "application/json", bytes.NewReader(body))
			if err != nil {
				errs[i] = err
				return
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusOK {
				errs[i] = errStatus(res.StatusCode)
				return
			}
			var payload shortenResponse
			if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
				errs[i] = err
				return
			}
			codes[i] = payload.Code
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
	}
	first := codes[0]
	if first == "" {
		t.Fatal("shorten returned an empty code")
	}
	for i, code := range codes {
		if code != first {
			t.Fatalf("worker %d returned %s, want %s", i, code, first)
		}
	}

	var count int
	if err := s.db.QueryRow(context.Background(), `
		SELECT count(*) FROM links WHERE url = $1 AND expires_at IS NULL
	`, original).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("stored %d permanent rows, want 1", count)
	}
}

func TestNewLinkWritesOutboxOnce(t *testing.T) {
	s := openTestStore(t)
	srv := newTestServer(t, s)
	original := "https://example.com/outbox-" + uuid.NewString()

	t.Cleanup(func() {
		_, _ = s.db.Exec(context.Background(), `
			DELETE FROM outbox
			WHERE payload->>'code' IN (SELECT code FROM links WHERE url = $1)
		`, original)
		_, _ = s.db.Exec(context.Background(), `DELETE FROM links WHERE url = $1`, original)
	})

	shorten := func() string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"url": original})
		res, err := http.Post(srv.URL+"/api/shorten", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatalf("shorten: %v", err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("shorten status %d", res.StatusCode)
		}
		var payload shortenResponse
		if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
			t.Fatalf("decode shorten: %v", err)
		}
		return payload.Code
	}

	code := shorten()
	if code == "" {
		t.Fatal("shorten returned an empty code")
	}
	if again := shorten(); again != code {
		t.Fatalf("repeat shorten returned %s, want %s", again, code)
	}

	var count int
	if err := s.db.QueryRow(context.Background(), `
		SELECT count(*) FROM outbox WHERE payload->>'code' = $1
	`, code).Scan(&count); err != nil {
		t.Fatalf("count outbox: %v", err)
	}
	if count != 1 {
		t.Fatalf("outbox rows %d, want 1", count)
	}
}

type statusError int

func (e statusError) Error() string { return http.StatusText(int(e)) }

func errStatus(code int) error { return statusError(code) }

func openTestStore(t *testing.T) *store {
	t.Helper()
	loadDotEnv(".env")
	loadDotEnv("../../.env")

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is required for shortener tests")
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
	if _, err := ensureSchema(ctx, db); err != nil {
		t.Fatalf("ensure schema: %v", err)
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

	return &store{db: db}
}

func newTestServer(t *testing.T, s *store) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/shorten", s.handleShorten)
	srv := httptest.NewServer(withCORS(mux))
	t.Cleanup(srv.Close)
	return srv
}
