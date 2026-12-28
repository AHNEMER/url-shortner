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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const processedEventRetention = 7 * 24 * time.Hour

type store struct {
	db *pgxpool.Pool
}

type analyticsHour struct {
	Hour   time.Time `json:"hour"`
	Clicks int64     `json:"clicks"`
}

type analyticsResponse struct {
	Code        string          `json:"code"`
	OriginalURL string          `json:"originalUrl"`
	Total       int64           `json:"total"`
	Hours       []analyticsHour `json:"hours"`
}

type analyticsLink struct {
	Code        string     `json:"code"`
	OriginalURL string     `json:"originalUrl"`
	CreatedAt   time.Time  `json:"createdAt"`
	ExpiresAt   *time.Time `json:"expiresAt"`
	Total       int64      `json:"total"`
}

type analyticsListResponse struct {
	Links []analyticsLink `json:"links"`
	Limit int             `json:"limit"`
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
	if err := ensureSchema(ctx, db); err != nil {
		log.Fatalf("ensure schema: %v", err)
	}

	startWorker(db)
	go purgeProcessedEvents(db)

	s := &store{db: db}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/analytics", s.handleAnalyticsList)
	mux.HandleFunc("/api/analytics/", s.handleAnalytics)

	addr := ":8081"
	log.Printf("fold analytics listening on http://localhost%s", addr)
	log.Fatal(http.ListenAndServe(addr, withCORS(mux)))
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

func ensureSchema(ctx context.Context, db *pgxpool.Pool) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS processed_events (
		  event_id     text PRIMARY KEY,
		  processed_at timestamptz NOT NULL DEFAULT now()
		)`,
		`ALTER TABLE processed_events
		  ADD COLUMN IF NOT EXISTS processed_at timestamptz NOT NULL DEFAULT now()`,
		`CREATE TABLE IF NOT EXISTS link_clicks_hourly (
		  code   text NOT NULL,
		  hour   timestamptz NOT NULL,
		  clicks bigint NOT NULL,
		  PRIMARY KEY (code, hour)
		)`,
		`CREATE TABLE IF NOT EXISTS link_stats_daily (
		  day     date PRIMARY KEY,
		  created bigint NOT NULL
		)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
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

func (s *store) handleAnalyticsList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "Use GET for this endpoint.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	rows, err := s.db.Query(ctx, `
		SELECT l.code, l.url, l.created_at, l.expires_at, COALESCE(SUM(c.clicks), 0) AS total
		FROM links l
		LEFT JOIN link_clicks_hourly c ON c.code = l.code
		GROUP BY l.code, l.url, l.created_at, l.expires_at
		ORDER BY total DESC, l.created_at DESC
		LIMIT 50
	`)
	if err != nil {
		log.Printf("analytics list: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not load analytics.")
		return
	}
	defer rows.Close()

	resp := analyticsListResponse{Links: []analyticsLink{}, Limit: 50}
	for rows.Next() {
		var link analyticsLink
		if err := rows.Scan(&link.Code, &link.OriginalURL, &link.CreatedAt, &link.ExpiresAt, &link.Total); err != nil {
			log.Printf("analytics list scan: %v", err)
			writeError(w, http.StatusInternalServerError, "Could not load analytics.")
			return
		}
		resp.Links = append(resp.Links, link)
	}
	if err := rows.Err(); err != nil {
		log.Printf("analytics list rows: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not load analytics.")
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func (s *store) handleAnalytics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "Use GET for this endpoint.")
		return
	}

	code := strings.TrimPrefix(r.URL.Path, "/api/analytics/")
	if code == "" || strings.Contains(code, "/") {
		writeError(w, http.StatusBadRequest, "Provide a short code.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	var original string
	err := s.db.QueryRow(ctx, `SELECT url FROM links WHERE code = $1`, code).Scan(&original)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "That short URL was not found.")
		return
	}
	if err != nil {
		log.Printf("analytics lookup: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not load analytics.")
		return
	}

	rows, err := s.db.Query(ctx, `
		SELECT hour, clicks
		FROM link_clicks_hourly
		WHERE code = $1
		ORDER BY hour
	`, code)
	if err != nil {
		log.Printf("analytics query: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not load analytics.")
		return
	}
	defer rows.Close()

	resp := analyticsResponse{Code: code, OriginalURL: original, Hours: []analyticsHour{}}
	for rows.Next() {
		var hour analyticsHour
		if err := rows.Scan(&hour.Hour, &hour.Clicks); err != nil {
			log.Printf("analytics scan: %v", err)
			writeError(w, http.StatusInternalServerError, "Could not load analytics.")
			return
		}
		resp.Total += hour.Clicks
		resp.Hours = append(resp.Hours, hour)
	}
	if err := rows.Err(); err != nil {
		log.Printf("analytics rows: %v", err)
		writeError(w, http.StatusInternalServerError, "Could not load analytics.")
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

func purgeProcessedEvents(db *pgxpool.Pool) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := db.Exec(ctx, `
			DELETE FROM processed_events
			WHERE processed_at < now() - make_interval(secs => $1)
		`, int(processedEventRetention.Seconds()))
		cancel()
		if err != nil {
			log.Printf("purge processed events: %v", err)
		}
		<-ticker.C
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
