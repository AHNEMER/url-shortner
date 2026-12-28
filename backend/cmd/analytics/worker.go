package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"time"

	"fold/internal/clicks"

	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"
)

var errRabbitDown = errors.New("rabbitmq is not connected")

func startWorker(db *pgxpool.Pool) {
	url := os.Getenv("RABBITMQ_URL")
	if url == "" {
		url = "amqp://guest:guest@localhost:5672/"
	}
	go reconnectLoop(url, db)
}

func reconnectLoop(url string, db *pgxpool.Pool) {
	for {
		if err := consume(url, db); err != nil {
			log.Printf("rabbitmq: %v", err)
		}
		time.Sleep(2 * time.Second)
	}
}

func consume(url string, db *pgxpool.Pool) error {
	conn, err := amqp.Dial(url)
	if err != nil {
		return err
	}
	defer conn.Close()

	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	if err := clicks.DeclareQueues(ch); err != nil {
		return err
	}
	if err := ch.Qos(20, 0, false); err != nil {
		return err
	}
	msgs, err := ch.Consume("clicks", "", false, false, false, false, nil)
	if err != nil {
		return err
	}

	linksCh, err := conn.Channel()
	if err != nil {
		return err
	}
	go func() {
		if err := consumeLinks(context.Background(), db, linksCh); err != nil {
			log.Printf("links consumer: %v", err)
		}
	}()

	log.Printf("rabbitmq connected")
	closed := conn.NotifyClose(make(chan *amqp.Error, 1))
	for {
		select {
		case err := <-closed:
			if err != nil {
				return err
			}
			return errRabbitDown
		case d, ok := <-msgs:
			if !ok {
				return errRabbitDown
			}
			handleDelivery(db, d)
		}
	}
}

func handleDelivery(db *pgxpool.Pool, d amqp.Delivery) {
	var c clicks.Click
	if err := json.Unmarshal(d.Body, &c); err != nil {
		_ = d.Reject(false)
		return
	}
	if err := saveClick(context.Background(), db, c); err != nil {
		log.Printf("save click: %v", err)
		time.Sleep(time.Second)
		_ = d.Reject(true)
		return
	}
	_ = d.Ack(false)
}

func saveClick(ctx context.Context, db *pgxpool.Pool, c clicks.Click) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx,
		`INSERT INTO processed_events (event_id) VALUES ($1) ON CONFLICT DO NOTHING`, c.EventID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO link_clicks_hourly (code, hour, clicks)
		 VALUES ($1, date_trunc('hour', $2::timestamptz), 1)
		 ON CONFLICT (code, hour) DO UPDATE SET clicks = link_clicks_hourly.clicks + 1`,
		c.Code, c.At); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type linkCreated struct {
	EventID string `json:"event_id"`
	Code    string `json:"code"`
}

func saveLink(ctx context.Context, db *pgxpool.Pool, e linkCreated) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `INSERT INTO processed_events (event_id)
	  VALUES ($1) ON CONFLICT DO NOTHING`, e.EventID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil // already counted
	}

	_, err = tx.Exec(ctx, `INSERT INTO link_stats_daily (day, created)
	  SELECT (created_at AT TIME ZONE 'Asia/Riyadh')::date, 1 FROM links WHERE code = $1
	  ON CONFLICT (day) DO UPDATE SET created = link_stats_daily.created + 1`, e.Code)
	if err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func consumeLinks(ctx context.Context, db *pgxpool.Pool, ch *amqp.Channel) error {
	msgs, err := ch.Consume("links", "", false, false, false, false, nil)
	if err != nil {
		return err
	}
	for m := range msgs {
		var e linkCreated
		if json.Unmarshal(m.Body, &e) != nil || e.EventID == "" {
			_ = m.Reject(false) // bad message
			continue
		}
		if err := saveLink(ctx, db, e); err != nil {
			log.Printf("save link: %v", err)
			time.Sleep(time.Second)
			_ = m.Reject(true) // try again
			continue
		}
		_ = m.Ack(false)
	}
	return errors.New("links consumer closed")
}
