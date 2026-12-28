package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

const cacheTTL = time.Hour
const l1TTL = 30 * time.Second

type store struct {
	db          *pgxpool.Pool
	cache       *redis.Client
	l1          *ristretto.Cache[string, string]
	recordClick func(code string)
}

type errorResponse struct {
	Error string `json:"error"`
}

func main() {
	loadDotEnv(".env")
	loadDotEnv("../../.env")

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		log.Fatal("DATABASE_URL is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		log.Fatalf("connect database: %v", err)
	}
	defer db.Close()

	if err := db.Ping(ctx); err != nil {
		log.Fatalf("ping database: %v", err)
	}

	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		redisURL = "redis://localhost:6379"
	}
	redisOpts, err := redis.ParseURL(redisURL)
	if err != nil {
		log.Fatalf("parse REDIS_URL: %v", err)
	}
	cache := redis.NewClient(redisOpts)
	defer cache.Close()
	if err := cache.Ping(ctx).Err(); err != nil {
		log.Fatalf("ping redis: %v", err)
	}

	l1, err := newL1()
	if err != nil {
		log.Fatalf("l1 cache: %v", err)
	}
	defer l1.Close()

	recordClick := startPublisher()
	s := &store{db: db, cache: cache, l1: l1, recordClick: recordClick}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/", s.handleRedirect)

	addr := listenAddr()
	log.Printf("fold redirector listening on http://localhost%s", addr)
	log.Fatal(http.ListenAndServe(addr, withCORS(mux)))
}

func listenAddr() string {
	if port := os.Getenv("PORT"); port != "" {
		return ":" + port
	}
	return ":8080"
}

func loadDotEnv(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if os.Getenv(key) == "" {
			_ = os.Setenv(key, value)
		}
	}
}

func withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *store) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "Use GET for this endpoint.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.db.Ping(ctx); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Database is not reachable.")
		return
	}
	if err := s.cache.Ping(ctx).Err(); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Cache is not reachable.")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *store) handleRedirect(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("Fold redirector. Open a six-character short code."))
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "Use GET for short links.")
		return
	}

	code := strings.TrimPrefix(r.URL.Path, "/")
	if code == "" || strings.Contains(code, "/") {
		http.NotFound(w, r)
		return
	}

	host, _ := os.Hostname()
	log.Println("served by", host, code)

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	original, err := s.lookup(ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("redirect: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not open that short URL.")
		return
	}

	if r.Method == http.MethodGet && s.recordClick != nil {
		s.recordClick(code)
	}

	http.Redirect(w, r, original, http.StatusFound)
}

func cacheKey(code string) string {
	return "link:" + code
}

func cacheOn() bool {
	return os.Getenv("CACHE") != "off"
}

func newL1() (*ristretto.Cache[string, string], error) {
	return ristretto.NewCache(&ristretto.Config[string, string]{
		NumCounters:        100_000,
		MaxCost:            10_000,
		BufferItems:        64,
		IgnoreInternalCost: true, // MaxCost = number of links
	})
}

func (s *store) l1Get(code string) (string, bool) {
	if s.l1 == nil {
		return "", false
	}
	return s.l1.Get(code)
}

func (s *store) rememberL1(ctx context.Context, code, url string) {
	if s.l1 == nil {
		return
	}
	ttl, err := s.cache.PTTL(ctx, cacheKey(code)).Result()
	if err != nil || ttl <= 0 {
		return
	}
	s.l1.SetWithTTL(code, url, 1, min(ttl, l1TTL))
}

func (s *store) lookup(ctx context.Context, code string) (string, error) {
	if cacheOn() {
		if url, ok := s.l1Get(code); ok {
			log.Println("l1 hit", code)
			return url, nil
		}
		cached, err := s.cache.Get(ctx, cacheKey(code)).Result()
		if err == nil {
			s.rememberL1(ctx, code, cached)
			return cached, nil
		}
		if !errors.Is(err, redis.Nil) {
			log.Printf("redis get: %v", err)
		}
	}

	var original string
	var expiresAt *time.Time
	err := s.db.QueryRow(ctx, `
		SELECT url, expires_at
		FROM links
		WHERE code = $1
		  AND (expires_at IS NULL OR expires_at > now())
	`, code).Scan(&original, &expiresAt)
	if err != nil {
		return "", err
	}

	if cacheOn() {
		s.cacheLink(ctx, code, original, expiresAt)
		s.rememberL1(ctx, code, original)
	}
	return original, nil
}

func cacheDuration(expiresAt *time.Time, now time.Time) time.Duration {
	ttl := cacheTTL
	if expiresAt != nil {
		remaining := expiresAt.Sub(now)
		if remaining < ttl {
			ttl = remaining
		}
	}
	return ttl
}

func (s *store) cacheLink(ctx context.Context, code, original string, expiresAt *time.Time) {
	ttl := cacheDuration(expiresAt, time.Now())
	if ttl <= 0 {
		return
	}
	if err := s.cache.Set(ctx, cacheKey(code), original, ttl).Err(); err != nil {
		log.Printf("redis set: %v", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}
