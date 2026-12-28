package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"sync"
	"time"

	"fold/internal/clicks"

	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
)

type publisher struct {
	url string
	buf chan clicks.Click

	mu   sync.Mutex
	conn *amqp.Connection
	ch   *amqp.Channel
}

var errRabbitDown = errors.New("rabbitmq is not connected")

// startPublisher returns a function that records a click without blocking.
// Redirects keep working if RabbitMQ is down, and the publisher reconnects when it returns.
// Clicks that arrive while RabbitMQ is unavailable may be lost.
func startPublisher() func(code string) {
	url := os.Getenv("RABBITMQ_URL")
	if url == "" {
		url = "amqp://guest:guest@localhost:5672/"
	}

	p := &publisher{
		url: url,
		buf: make(chan clicks.Click, 1000),
	}
	go p.reconnectLoop()
	go p.publishLoop()
	return p.record
}

func (p *publisher) record(code string) {
	select {
	case p.buf <- clicks.Click{EventID: uuid.NewString(), Code: code, At: time.Now().UTC()}:
	default: // buffer full: drop rather than slow the redirect
	}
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

	p.mu.Lock()
	p.conn = conn
	p.ch = ch
	p.mu.Unlock()
	log.Printf("rabbitmq connected")

	closed := conn.NotifyClose(make(chan *amqp.Error, 1))
	err = <-closed
	if err != nil {
		return err
	}
	return errRabbitDown
}

func (p *publisher) publishLoop() {
	for c := range p.buf {
		if err := p.publish(c); err != nil {
			log.Printf("publish: %v", err)
		}
	}
}

func (p *publisher) publish(c clicks.Click) error {
	p.mu.Lock()
	ch := p.ch
	p.mu.Unlock()
	if ch == nil {
		return errRabbitDown
	}

	body, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return ch.PublishWithContext(context.Background(), "", "clicks", false, false,
		amqp.Publishing{DeliveryMode: amqp.Persistent, ContentType: "application/json", Body: body})
}

func (p *publisher) close() {
	p.mu.Lock()
	conn := p.conn
	p.conn = nil
	p.ch = nil
	p.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}
