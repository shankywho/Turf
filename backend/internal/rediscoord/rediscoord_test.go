package rediscoord

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/shankywho/turf/backend/internal/protocol"
)

func setupMiniRedis(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return mr, client
}

func TestGuardAcquireFinalizeLifecycle(t *testing.T) {
	_, client := setupMiniRedis(t)
	guard := NewGuard(client)
	ctx := context.Background()

	// 1. First acquire succeeds.
	acq, err := guard.Acquire(ctx, "u1", "req-1", "lease-1")
	if err != nil || acq.Status != AcquireOK {
		t.Fatalf("expected ACQUIRED, got %+v err=%v", acq, err)
	}

	// 2. Duplicate same reqId while pending -> IN_PROGRESS.
	dup, err := guard.Acquire(ctx, "u1", "req-1", "lease-x")
	if err != nil || dup.Status != AcquireInProgress {
		t.Fatalf("expected IN_PROGRESS, got %+v err=%v", dup, err)
	}

	// 3. Different reqId while in-flight -> IN_FLIGHT.
	inflight, err := guard.Acquire(ctx, "u1", "req-2", "lease-2")
	if err != nil || inflight.Status != AcquireInFlight {
		t.Fatalf("expected IN_FLIGHT, got %+v err=%v", inflight, err)
	}

	// 4. Finalize with wrong leaseToken does NOT delete active inflight lock.
	if err := guard.Finalize(ctx, "u1", "req-1", "wrong-lease", OutcomeError, ""); err != nil {
		t.Fatalf("finalize wrong lease error: %v", err)
	}
	stillLocked, err := guard.Acquire(ctx, "u1", "req-2", "lease-2")
	if err != nil || stillLocked.Status != AcquireInFlight {
		t.Fatalf("expected inflight lock preserved on wrong lease, got %+v err=%v", stillLocked, err)
	}

	// 5. Finalize SUCCESS caches ACK and sets cooldown.
	ackJSON := `{"type":"capture_ack","clientReqId":"req-1"}`
	if err := guard.Finalize(ctx, "u1", "req-1", "lease-1", OutcomeSuccess, ackJSON); err != nil {
		t.Fatalf("finalize success error: %v", err)
	}

	// 6. Retry of req-1 replays cached ACK instead of COOLDOWN.
	replay, err := guard.Acquire(ctx, "u1", "req-1", "lease-replay")
	if err != nil || replay.Status != AcquireReplay || replay.Payload != ackJSON {
		t.Fatalf("expected REPLAY with ackJSON, got %+v err=%v", replay, err)
	}

	// 7. New req-2 hits COOLDOWN with positive retryAfterMs.
	cd, err := guard.Acquire(ctx, "u1", "req-2", "lease-2")
	if err != nil || cd.Status != AcquireCooldown || cd.RetryAfterMs <= 0 {
		t.Fatalf("expected COOLDOWN with positive retryAfterMs, got %+v err=%v", cd, err)
	}
}

func TestGuardConflictDoesNotBurnCooldownAndErrorIsRetryable(t *testing.T) {
	_, client := setupMiniRedis(t)
	guard := NewGuard(client)
	ctx := context.Background()

	// CONFLICT: releases inflight, caches replay, does NOT set cooldown.
	if acq, err := guard.Acquire(ctx, "u2", "req-c1", "l1"); err != nil || acq.Status != AcquireOK {
		t.Fatalf("acquire conflict test failed: %+v err=%v", acq, err)
	}
	rejJSON := `{"type":"capture_rejected","reason":"LOCKED_BY_OTHER"}`
	if err := guard.Finalize(ctx, "u2", "req-c1", "l1", OutcomeConflict, rejJSON); err != nil {
		t.Fatalf("finalize conflict error: %v", err)
	}
	replay, err := guard.Acquire(ctx, "u2", "req-c1", "l-rep")
	if err != nil || replay.Status != AcquireReplay || replay.Payload != rejJSON {
		t.Fatalf("expected REPLAY for conflict, got %+v err=%v", replay, err)
	}
	next, err := guard.Acquire(ctx, "u2", "req-c2", "l2")
	if err != nil || next.Status != AcquireOK {
		t.Fatalf("expected immediate ACQUIRED after conflict (no cooldown), got %+v err=%v", next, err)
	}

	// ERROR: releases inflight and deletes PENDING idem so same reqId retries cleanly.
	if err := guard.Finalize(ctx, "u2", "req-c2", "l2", OutcomeError, ""); err != nil {
		t.Fatalf("finalize error failed: %v", err)
	}
	retry, err := guard.Acquire(ctx, "u2", "req-c2", "l3")
	if err != nil || retry.Status != AcquireOK {
		t.Fatalf("expected same reqId retryable after ERROR, got %+v err=%v", retry, err)
	}
}

func TestRedisBusPublishReceiveAndReady(t *testing.T) {
	_, client := setupMiniRedis(t)
	bus := NewRedisBus(client, nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gotCh := make(chan protocol.BusEvent, 2)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		_ = bus.Run(ctx, func(ev protocol.BusEvent) {
			gotCh <- ev
		}, nil)
	}()

	select {
	case <-bus.ReadyCh():
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for bus ReadyCh")
	}
	if !bus.Ready() {
		t.Fatal("expected bus.Ready() == true")
	}

	deltaEv, err := protocol.NewBusEvent(protocol.BusKindDelta, 1, protocol.DeltaMessage{
		Type:    protocol.TypeDelta,
		Seq:     1,
		BlockID: 10,
	})
	if err != nil {
		t.Fatalf("NewBusEvent delta: %v", err)
	}
	profEv, err := protocol.NewBusEvent(protocol.BusKindProfileUpdated, 0, protocol.ProfileUpdatedMessage{
		Type: protocol.TypeProfileUpdated,
		User: protocol.UserDTO{ID: "u1", DisplayName: "Ada", Color: "#C94A38"},
	})
	if err != nil {
		t.Fatalf("NewBusEvent profile: %v", err)
	}

	if err := bus.Publish(ctx, deltaEv); err != nil {
		t.Fatalf("publish delta: %v", err)
	}
	if err := bus.Publish(ctx, profEv); err != nil {
		t.Fatalf("publish profile: %v", err)
	}

	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		select {
		case ev := <-gotCh:
			seen[ev.Kind] = true
			if ev.Kind == protocol.BusKindDelta && ev.Seq != 1 {
				t.Fatalf("unexpected delta seq: %d", ev.Seq)
			}
			if ev.Kind == protocol.BusKindProfileUpdated {
				var pm protocol.ProfileUpdatedMessage
				if err := json.Unmarshal(ev.Payload, &pm); err != nil || pm.User.DisplayName != "Ada" {
					t.Fatalf("unexpected profile payload: %s err=%v", string(ev.Payload), err)
				}
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for pubsub event")
		}
	}
	if !seen[protocol.BusKindDelta] || !seen[protocol.BusKindProfileUpdated] {
		t.Fatalf("missing expected events: %+v", seen)
	}

	cancel()
	<-doneCh
}

func TestPresenceMultiTabPromoteAndExpiry(t *testing.T) {
	_, client := setupMiniRedis(t)
	now := time.Unix(1000, 0)
	p := NewPresence(client)
	p.nowFn = func() time.Time { return now }
	ctx := context.Background()

	// Two tabs for same user count as 1.
	if err := p.Heartbeat(ctx, UserMember("u1", "c1")); err != nil {
		t.Fatalf("heartbeat tab1: %v", err)
	}
	if err := p.Heartbeat(ctx, UserMember("u1", "c2")); err != nil {
		t.Fatalf("heartbeat tab2: %v", err)
	}
	cnt, err := p.Count(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("expected 1 distinct user for 2 tabs, got %d err=%v", cnt, err)
	}

	// Closing one tab keeps count 1.
	if err := p.Remove(ctx, UserMember("u1", "c1")); err != nil {
		t.Fatalf("remove tab1: %v", err)
	}
	cnt, err = p.Count(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("expected count 1 after closing 1 tab, got %d err=%v", cnt, err)
	}

	// Spectator joins -> count 2; promote spectator -> still 2 (no double count).
	if err := p.Heartbeat(ctx, SpectatorMember("c3")); err != nil {
		t.Fatalf("heartbeat spectator: %v", err)
	}
	cnt, err = p.Count(ctx)
	if err != nil || cnt != 2 {
		t.Fatalf("expected count 2 with spectator, got %d err=%v", cnt, err)
	}
	if err := p.Promote(ctx, "c3", "u2"); err != nil {
		t.Fatalf("promote spectator: %v", err)
	}
	cnt, err = p.Count(ctx)
	if err != nil || cnt != 2 {
		t.Fatalf("expected count 2 after promote, got %d err=%v", cnt, err)
	}

	// Advance clock past TTL -> expired entries pruned to 0.
	now = now.Add(PresenceTTL + time.Second)
	cnt, err = p.Count(ctx)
	if err != nil || cnt != 0 {
		t.Fatalf("expected count 0 after expiry, got %d err=%v", cnt, err)
	}
}
