package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"
)

func insertOutbox(ctx context.Context, tx pgx.Tx, code string) error {
	id := uuid.NewString()
	_, err := tx.Exec(ctx, `
		INSERT INTO outbox (event_id, payload)
		VALUES ($1, jsonb_build_object('event_id', $1::text, 'code', $2::text))
	`, id, code)
	return err
}

func (p *publisher) relayLoop(db *pgxpool.Pool) {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := p.relayOnce(ctx, db); err != nil {
			log.Printf("relay: %v", err)
		}
		cancel()
		time.Sleep(time.Second)
	}
}

func (p *publisher) relayOnce(ctx context.Context, db *pgxpool.Pool) error {
	p.mu.Lock()
	ch := p.relayCh
	p.mu.Unlock()
	if ch == nil {
		return nil
	}
	return relay(ctx, db, ch)
}

func relay(ctx context.Context, db *pgxpool.Pool, ch *amqp.Channel) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		SELECT id, payload::text AS payload
		FROM outbox
		WHERE sent_at IS NULL
		ORDER BY id
		LIMIT 100
		FOR UPDATE SKIP LOCKED
	`)
	if err != nil {
		return err
	}
	events, err := pgx.CollectRows(rows, pgx.RowToStructByName[struct {
		ID      int64
		Payload string
	}])
	if err != nil {
		return err
	}

	for _, e := range events {
		conf, err := ch.PublishWithDeferredConfirmWithContext(ctx, "", "links", false, false,
			amqp.Publishing{DeliveryMode: amqp.Persistent, Body: []byte(e.Payload)})
		if err != nil {
			return err
		}
		if ok, err := conf.WaitContext(ctx); err != nil || !ok {
			return fmt.Errorf("publish not confirmed: %v", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE outbox SET sent_at = now() WHERE id = $1`, e.ID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
