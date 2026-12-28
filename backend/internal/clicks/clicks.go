package clicks

import (
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// Click is the event published after a successful redirect.
type Click struct {
	EventID string    `json:"event_id"`
	Code    string    `json:"code"`
	At      time.Time `json:"at"`
}

// DeclareQueues creates the click queues and the links queue.
func DeclareQueues(ch *amqp.Channel) error {
	if _, err := ch.QueueDeclare("clicks.dead", true, false, false, false, nil); err != nil {
		return err
	}
	if _, err := ch.QueueDeclare("clicks", true, false, false, false, amqp.Table{
		"x-queue-type":              "quorum",
		"x-delivery-limit":          int32(5),
		"x-dead-letter-exchange":    "",
		"x-dead-letter-routing-key": "clicks.dead",
	}); err != nil {
		return err
	}
	_, err := ch.QueueDeclare("links", true, false, false, false, nil)
	return err
}
