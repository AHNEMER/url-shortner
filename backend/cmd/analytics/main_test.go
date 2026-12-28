package main

import (
	"context"
	"os"
	"testing"
	"time"

	"fold/internal/clicks"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDuplicateLinkEventCountedOnce(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	code := "lnk" + uuid.NewString()[:3]
	eventID := uuid.NewString()
	url := "https://example.com/daily-" + uuid.NewString()

	var before int64
	daySQL := `(now() AT TIME ZONE 'Asia/Riyadh')::date`
	_ = db.QueryRow(ctx, `SELECT created FROM link_stats_daily WHERE day = `+daySQL).Scan(&before)

	_, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS links (
  id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  code       text NOT NULL UNIQUE,
  url        text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz
)`)
	if err != nil {
		t.Fatalf("create links: %v", err)
	}

	if _, err := db.Exec(ctx, `
		INSERT INTO links (code, url, expires_at) VALUES ($1, $2, NULL)
	`, code, url); err != nil {
		t.Fatalf("insert link: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM links WHERE code = $1`, code)
		_, _ = db.Exec(context.Background(), `DELETE FROM processed_events WHERE event_id = $1`, eventID)
		_, _ = db.Exec(context.Background(), `
			UPDATE link_stats_daily
			SET created = created - 1
			WHERE day = `+daySQL+` AND created > 0
		`)
	})

	event := linkCreated{EventID: eventID, Code: code}
	if err := saveLink(ctx, db, event); err != nil {
		t.Fatalf("first save: %v", err)
	}
	if err := saveLink(ctx, db, event); err != nil {
		t.Fatalf("second save: %v", err)
	}

	var after int64
	if err := db.QueryRow(ctx, `SELECT created FROM link_stats_daily WHERE day = `+daySQL).Scan(&after); err != nil {
		t.Fatalf("read daily stats: %v", err)
	}
	if after != before+1 {
		t.Fatalf("daily created %d, want %d", after, before+1)
	}
}

func TestDuplicateEventCountedOnce(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	code := "dup" + uuid.NewString()[:3]
	eventID := uuid.NewString()
	at := time.Now().UTC()

	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), `DELETE FROM link_clicks_hourly WHERE code = $1`, code)
		_, _ = db.Exec(context.Background(), `DELETE FROM processed_events WHERE event_id = $1`, eventID)
	})

	event := clicks.Click{EventID: eventID, Code: code, At: at}
	if err := saveClick(ctx, db, event); err != nil {
		t.Fatalf("first save: %v", err)
	}
	if err := saveClick(ctx, db, event); err != nil {
		t.Fatalf("second save: %v", err)
	}

	var total int64
	if err := db.QueryRow(ctx, `
		SELECT COALESCE(SUM(clicks), 0) FROM link_clicks_hourly WHERE code = $1
	`, code).Scan(&total); err != nil {
		t.Fatalf("count clicks: %v", err)
	}
	if total != 1 {
		t.Fatalf("duplicate event counted %d times, want 1", total)
	}
}

func openTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	loadDotEnv(".env")
	loadDotEnv("../../.env")

	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		t.Skip("DATABASE_URL is required for analytics tests")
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
	if err := ensureSchema(ctx, db); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	return db
}
