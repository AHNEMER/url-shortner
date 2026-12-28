package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

const alphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
const codeLength = 6
const cacheTTL = time.Hour

type store struct {
	db *pgxpool.Pool
}

type shortenRequest struct {
	URL              string `json:"url"`
	ExpiresInSeconds *int   `json:"expiresInSeconds"`
}

type shortenResponse struct {
	OriginalURL string `json:"originalUrl"`
	Code        string `json:"code"`
	ShortURL    string `json:"shortUrl"`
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
	dropped, err := ensureSchema(ctx, db)
	if err != nil {
		log.Fatalf("ensure schema: %v", err)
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
	if err := dropCachedCodes(ctx, cache, dropped); err != nil {
		log.Printf("drop duplicate cache keys: %v", err)
	}
	if err := capCacheTTLs(ctx, cache); err != nil {
		log.Printf("cap cache ttl: %v", err)
	}

	startRelay(db)

	s := &store{db: db}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		s.handleHealth(w, r, cache)
	})
	mux.HandleFunc("/api/shorten", s.handleShorten)

	addr := listenAddr()
	log.Printf("fold shortener listening on http://localhost%s", addr)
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

func ensureSchema(ctx context.Context, db *pgxpool.Pool) ([]string, error) {
	if _, err := db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS links (
		  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		  code       text NOT NULL UNIQUE,
		  url        text NOT NULL,
		  created_at timestamptz NOT NULL DEFAULT now(),
		  expires_at timestamptz
		)
	`); err != nil {
		return nil, err
	}
	dropped, err := dedupePermanentLinks(ctx, db)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(ctx, `
		CREATE UNIQUE INDEX IF NOT EXISTS links_url_permanent
		ON links (md5(url)) WHERE expires_at IS NULL
	`); err != nil {
		return nil, err
	}
	_, err = db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS outbox (
		  id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
		  event_id text  NOT NULL,
		  payload  jsonb NOT NULL,
		  sent_at  timestamptz
		)
	`)
	return dropped, err
}

func dedupePermanentLinks(ctx context.Context, db *pgxpool.Pool) ([]string, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT code
		FROM (
			SELECT code, row_number() OVER (PARTITION BY url ORDER BY created_at, id) AS rn
			FROM links
			WHERE expires_at IS NULL
		) ranked
		WHERE rn > 1
	`)
	if err != nil {
		return nil, err
	}
	var extras []string
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			rows.Close()
			return nil, err
		}
		extras = append(extras, code)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(extras) == 0 {
		return nil, tx.Commit(ctx)
	}

	var clicksTable *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.link_clicks_hourly')::text`).Scan(&clicksTable); err != nil {
		return nil, err
	}
	if clicksTable != nil {
		if _, err := tx.Exec(ctx, `
			INSERT INTO link_clicks_hourly (code, hour, clicks)
			SELECT keep.code, clicks.hour, SUM(clicks.clicks)
			FROM link_clicks_hourly clicks
			JOIN links dupe ON dupe.code = clicks.code
			JOIN (
				SELECT DISTINCT ON (url) url, code
				FROM links
				WHERE expires_at IS NULL
				ORDER BY url, created_at, id
			) keep ON keep.url = dupe.url
			WHERE dupe.expires_at IS NULL
			  AND dupe.code <> keep.code
			GROUP BY keep.code, clicks.hour
			ON CONFLICT (code, hour) DO UPDATE
			SET clicks = link_clicks_hourly.clicks + EXCLUDED.clicks
		`); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM link_clicks_hourly WHERE code = ANY($1)`, extras); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM links WHERE code = ANY($1)`, extras); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	log.Printf("removed %d duplicate permanent links", len(extras))
	return extras, nil
}

func dropCachedCodes(ctx context.Context, cache *redis.Client, codes []string) error {
	if len(codes) == 0 {
		return nil
	}
	keys := make([]string, len(codes))
	for i, code := range codes {
		keys[i] = cacheKey(code)
	}
	return cache.Del(ctx, keys...).Err()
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

func (s *store) handleHealth(w http.ResponseWriter, r *http.Request, cache *redis.Client) {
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
	if err := cache.Ping(ctx).Err(); err != nil {
		writeError(w, http.StatusServiceUnavailable, "Cache is not reachable.")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *store) handleShorten(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "Use POST for this endpoint.")
		return
	}

	var req shortenRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Send a JSON body with a url field.")
		return
	}

	original, err := normalizeURL(req.URL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var expiresAt *time.Time
	if req.ExpiresInSeconds != nil {
		if *req.ExpiresInSeconds <= 0 {
			writeError(w, http.StatusBadRequest, "expiresInSeconds must be greater than 0.")
			return
		}
		expiry := time.Now().Add(time.Duration(*req.ExpiresInSeconds) * time.Second)
		expiresAt = &expiry
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	code, err := s.remember(ctx, original, expiresAt)
	if err != nil {
		log.Printf("shorten: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not create a short URL.")
		return
	}

	writeJSON(w, http.StatusOK, shortenResponse{
		OriginalURL: original,
		Code:        code,
		ShortURL:    publicBase(r) + "/" + code,
	})
}

func cacheKey(code string) string {
	return "link:" + code
}

func capCacheTTLs(ctx context.Context, cache *redis.Client) error {
	var cursor uint64
	for {
		keys, next, err := cache.Scan(ctx, cursor, "link:*", 200).Result()
		if err != nil {
			return err
		}
		for _, key := range keys {
			ttl, err := cache.TTL(ctx, key).Result()
			if err != nil {
				return err
			}
			if ttl == time.Duration(-2) {
				continue
			}
			if ttl < 0 || ttl > cacheTTL {
				if err := cache.Expire(ctx, key, cacheTTL).Err(); err != nil {
					return err
				}
			}
		}
		cursor = next
		if cursor == 0 {
			return nil
		}
	}
}

func (s *store) remember(ctx context.Context, original string, expiresAt *time.Time) (string, error) {
	if expiresAt == nil {
		return s.rememberPermanent(ctx, original)
	}

	var existing string
	err := s.db.QueryRow(ctx, `
		SELECT code
		FROM links
		WHERE url = $1
		  AND (expires_at IS NULL OR expires_at > now())
		ORDER BY created_at DESC
		LIMIT 1
	`, original).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	for i := 0; i < 8; i++ {
		code, err := randomCode()
		if err != nil {
			return "", err
		}

		inserted, err := s.insertLink(ctx, code, original, expiresAt)
		if err != nil {
			return "", err
		}
		if inserted {
			return code, nil
		}
	}

	return "", errCollision
}

func (s *store) rememberPermanent(ctx context.Context, original string) (string, error) {
	if code, err := s.permanentCode(ctx, original); err == nil {
		return code, nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}

	for i := 0; i < 8; i++ {
		code, err := randomCode()
		if err != nil {
			return "", err
		}

		inserted, err := s.insertPermanentLink(ctx, code, original)
		if err != nil {
			return "", err
		}
		if inserted != "" {
			return inserted, nil
		}

		existing, lookupErr := s.permanentCode(ctx, original)
		if lookupErr == nil {
			return existing, nil
		}
		if !errors.Is(lookupErr, pgx.ErrNoRows) {
			return "", lookupErr
		}
	}

	return "", errCollision
}

func (s *store) insertLink(ctx context.Context, code, original string, expiresAt *time.Time) (bool, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	_, err = tx.Exec(ctx, `
		INSERT INTO links (code, url, expires_at)
		VALUES ($1, $2, $3)
	`, code, original, expiresAt)
	if err != nil {
		if isUniqueViolation(err) {
			return false, nil
		}
		return false, err
	}
	if err := insertOutbox(ctx, tx, code); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

func (s *store) insertPermanentLink(ctx context.Context, code, original string) (string, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)

	var inserted string
	err = tx.QueryRow(ctx, `
		INSERT INTO links (code, url, expires_at)
		VALUES ($1, $2, NULL)
		ON CONFLICT DO NOTHING
		RETURNING code
	`, code, original).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if err := insertOutbox(ctx, tx, inserted); err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	return inserted, nil
}

func (s *store) permanentCode(ctx context.Context, original string) (string, error) {
	var code string
	err := s.db.QueryRow(ctx, `
		SELECT code
		FROM links
		WHERE md5(url) = md5($1)
		  AND url = $1
		  AND expires_at IS NULL
	`, original).Scan(&code)
	return code, err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func randomCode() (string, error) {
	buf := make([]byte, codeLength)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for i, b := range buf {
		buf[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(buf), nil
}

func normalizeURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errEmptyURL
	}
	if !strings.Contains(trimmed, "://") {
		trimmed = "https://" + trimmed
	}

	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return "", errInvalidURL
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", errInvalidURL
	}
	return parsed.String(), nil
}

func publicBase(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if forwarded := r.Header.Get("X-Forwarded-Proto"); forwarded != "" {
		scheme = forwarded
	}
	return scheme + "://" + r.Host
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}

type constError string

func (e constError) Error() string { return string(e) }

const (
	errEmptyURL   constError = "Enter a URL to shorten."
	errInvalidURL constError = "Enter a valid http or https URL."
	errCollision  constError = "Could not create a short URL."
)
