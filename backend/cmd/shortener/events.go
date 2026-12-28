package main

import (
	"errors"
	"log"
	"os"
	"sync"
	"time"

	"fold/internal/clicks"

	"github.com/jackc/pgx/v5/pgxpool"
	amqp "github.com/rabbitmq/amqp091-go"
)

type publisher struct {
	url string

	mu      sync.Mutex
	conn    *amqp.Connection
	relayCh *amqp.Channel
}

var errRabbitDown = errors.New("rabbitmq is not connected")

func startRelay(db *pgxpool.Pool) {
	url := os.Getenv("RABBITMQ_URL")
	if url == "" {
		url = "amqp://guest:guest@localhost:5672/"
	}

	p := &publisher{url: url}
	go p.reconnectLoop()
	go p.relayLoop(db)
}

func (p *publisher) reconnectLoop() {
	for {
		if err := p.connect(); err != nil {
			log.Printf("rabbitmq: %v", err)
		}
		p.close()
		time.Sleep(2 * time.Second)
	}
}

func (p *publisher) connect() error {
	conn, err := amqp.Dial(p.url)
	if err != nil {
		return err
	}
	ch, err := conn.Channel()
	if err != nil {
		conn.Close()
		return err
	}
	if err := clicks.DeclareQueues(ch); err != nil {
		conn.Close()
		return err
	}
	if err := ch.Confirm(false); err != nil {
		conn.Close()
		return err
	}

	p.mu.Lock()
	p.conn = conn
	p.relayCh = ch
	p.mu.Unlock()
	log.Printf("rabbitmq connected")

	closed := conn.NotifyClose(make(chan *amqp.Error, 1))
	err = <-closed
	if err != nil {
		return err
	}
	return errRabbitDown
}

func (p *publisher) close() {
	p.mu.Lock()
	conn := p.conn
	p.conn = nil
	p.relayCh = nil
	p.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}
