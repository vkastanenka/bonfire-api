// Package redisx wraps Redis pub/sub with buffered delivery and gap tracking.
package redisx

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	channelBuffer    = 256
	subscribeTimeout = 5 * time.Second
)

// Message represents a single pub/sub delivery.
type Message struct {
	Payload string
	Gap     bool // True if earlier messages may have been dropped or missed.
}

// Subscription streams messages from a single Redis channel.
type Subscription struct {
	pubsub *redis.PubSub
	ch     chan Message
	done   chan struct{}
	stop   func()
}

// Channel returns the message stream; it closes after Close.
func (s *Subscription) Channel() <-chan Message {
	return s.ch
}

// Close ends the subscription.
func (s *Subscription) Close() error {
	s.stop()
	return s.pubsub.Close()
}

// listen forwards messages, reporting a gap when one is dropped.
func (s *Subscription) listen() {
	defer close(s.ch)

	for v := range s.pubsub.ChannelWithSubscriptions() {
		msg, ok := toMessage(v)
		if !ok {
			continue
		}

		select {
		case s.ch <- msg:
			continue
		default:
		}

		slog.Warn("redisx: subscription buffer full, dropping message")
		select {
		case s.ch <- Message{Gap: true}:
		case <-s.done:
			return
		}
	}
}

// PubSub publishes and subscribes to Redis channels.
type PubSub struct {
	client redis.UniversalClient
}

// NewPubSub returns a PubSub backed by client.
func NewPubSub(client redis.UniversalClient) *PubSub {
	return &PubSub{client: client}
}

// Publish sends one payload per channel in a single pipeline.
func (ps *PubSub) Publish(ctx context.Context, messages map[string][]byte) error {
	if len(messages) == 0 {
		return nil
	}

	pipe := ps.client.Pipeline()
	for channel, payload := range messages {
		pipe.Publish(ctx, channel, payload)
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("redisx: publish: %w", err)
	}
	return nil
}

// Subscribe opens a subscription to channel and returns after Redis confirms it.
func (ps *PubSub) Subscribe(ctx context.Context, channel string) (*Subscription, error) {
	pb := ps.client.Subscribe(ctx, channel)
	if _, err := pb.ReceiveTimeout(ctx, subscribeTimeout); err != nil {
		_ = pb.Close()
		return nil, fmt.Errorf("redisx: subscribe %s: %w", channel, err)
	}

	done := make(chan struct{})
	sub := &Subscription{
		pubsub: pb,
		ch:     make(chan Message, channelBuffer),
		done:   done,
		stop:   sync.OnceFunc(func() { close(done) }),
	}
	go sub.listen()
	return sub, nil
}

// toMessage normalizes go-redis pub/sub events into Message values.
// Unsubscribe, pong, and unrecognized events return ok=false so callers ignore them.
func toMessage(v any) (Message, bool) {
	switch m := v.(type) {
	case *redis.Message:
		return Message{Payload: m.Payload}, true
	case *redis.Subscription:
		if m.Kind != "subscribe" {
			return Message{}, false
		}
		return Message{Gap: true}, true
	default:
		return Message{}, false
	}
}
