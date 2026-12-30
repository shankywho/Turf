package rediscoord

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/shankywho/turf/backend/internal/protocol"
)

const DeltasChannel = "board:deltas"

// RedisBus fans out BusEvents across backend replicas via Redis Pub/Sub.
type RedisBus struct {
	client    *redis.Client
	channel   string
	logger    *slog.Logger
	ready     atomic.Bool
	readyOnce sync.Once
	readyCh   chan struct{}
}

// NewRedisBus creates a RedisBus subscribed to DeltasChannel.
func NewRedisBus(client *redis.Client, logger *slog.Logger) *RedisBus {
	return &RedisBus{
		client:  client,
		channel: DeltasChannel,
		logger:  logger,
		readyCh: make(chan struct{}),
	}
}

// Ready reports whether the Pub/Sub subscription is currently active.
func (b *RedisBus) Ready() bool {
	return b.ready.Load()
}

// ReadyCh is closed once the initial subscription is confirmed.
func (b *RedisBus) ReadyCh() <-chan struct{} {
	return b.readyCh
}

// Publish sends a BusEvent over Redis Pub/Sub.
func (b *RedisBus) Publish(ctx context.Context, ev protocol.BusEvent) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal bus event: %w", err)
	}
	if err := b.client.Publish(ctx, b.channel, data).Err(); err != nil {
		return fmt.Errorf("publish bus event: %w", err)
	}
	return nil
}

// Run maintains the Pub/Sub subscription until ctx is cancelled, reconnecting with
// jittered backoff (200ms -> 2s cap). onReconnect is invoked after each re-subscription
// (not on the very first connect).
func (b *RedisBus) Run(ctx context.Context, onEvent func(protocol.BusEvent), onReconnect func()) error {
	backoff := 200 * time.Millisecond
	const maxBackoff = 2 * time.Second
	hasConnectedOnce := false

	for {
		if ctx.Err() != nil {
			b.ready.Store(false)
			return ctx.Err()
		}

		sub := b.client.Subscribe(ctx, b.channel)
		msg, err := sub.Receive(ctx)
		if err != nil {
			_ = sub.Close()
			b.ready.Store(false)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if b.logger != nil {
				b.logger.Warn("redis pubsub subscribe failed; retrying", "error", err, "backoff", backoff)
			}
			if !sleepWithJitter(ctx, backoff) {
				return ctx.Err()
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		if _, ok := msg.(*redis.Subscription); !ok {
			_ = sub.Close()
			b.ready.Store(false)
			continue
		}

		backoff = 200 * time.Millisecond
		b.ready.Store(true)
		b.readyOnce.Do(func() { close(b.readyCh) })

		if hasConnectedOnce && onReconnect != nil {
			onReconnect()
		}
		hasConnectedOnce = true

		ch := sub.Channel()
		disconnected := false
		for !disconnected {
			select {
			case <-ctx.Done():
				b.ready.Store(false)
				_ = sub.Close()
				return ctx.Err()
			case m, ok := <-ch:
				if !ok {
					disconnected = true
					break
				}
				var ev protocol.BusEvent
				if err := json.Unmarshal([]byte(m.Payload), &ev); err != nil {
					if b.logger != nil {
						b.logger.Warn("failed to decode pubsub bus event", "error", err)
					}
					continue
				}
				if onEvent != nil {
					onEvent(ev)
				}
			}
		}

		b.ready.Store(false)
		_ = sub.Close()
		if !sleepWithJitter(ctx, backoff) {
			return ctx.Err()
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func sleepWithJitter(ctx context.Context, base time.Duration) bool {
	jitter := time.Duration(rand.Int64N(int64(base/2) + 1))
	timer := time.NewTimer(base + jitter)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
