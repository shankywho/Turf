package game

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/rediscoord"
)

type fakeRepo struct {
	res CaptureDBResult
	err error
}

func (f *fakeRepo) CaptureBlock(_ context.Context, _ uuid.UUID, _ int, _ int64) (CaptureDBResult, error) {
	return f.res, f.err
}

type fakeGuard struct {
	acqRes       rediscoord.AcquireResult
	acqErr       error
	lastOutcome  string
	lastIdemJSON string
	finalizeCnt  int
}

func (f *fakeGuard) Acquire(_ context.Context, _, _, _ string) (rediscoord.AcquireResult, error) {
	return f.acqRes, f.acqErr
}

func (f *fakeGuard) Finalize(_ context.Context, _, _, _, outcome, idemJSON string) error {
	f.finalizeCnt++
	f.lastOutcome = outcome
	f.lastIdemJSON = idemJSON
	return nil
}

type fakePublisher struct {
	events []protocol.BusEvent
	err    error
}

func (f *fakePublisher) Publish(_ context.Context, ev protocol.BusEvent) error {
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, ev)
	return nil
}

func decodeRejection(t *testing.T, raw []byte) protocol.CaptureRejectedMessage {
	t.Helper()
	var msg protocol.CaptureRejectedMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		t.Fatalf("decode rejection: %v (%s)", err, string(raw))
	}
	return msg
}

func TestServiceValidationRejectsWithoutTouchingRedis(t *testing.T) {
	guard := &fakeGuard{acqErr: errors.New("should not be called")}
	svc := NewService(&fakeRepo{}, guard, &fakePublisher{}, nil)
	uid := uuid.New()

	cases := []protocol.CaptureRequest{
		{ClientReqID: "", BlockID: 0, ExpectedVersion: 0},
		{ClientReqID: "bad req id", BlockID: 0, ExpectedVersion: 0},
		{ClientReqID: "ok", BlockID: -1, ExpectedVersion: 0},
		{ClientReqID: "ok", BlockID: 1000, ExpectedVersion: 0},
		{ClientReqID: "ok", BlockID: 5, ExpectedVersion: -1},
	}

	for _, req := range cases {
		out := svc.HandleCapture(context.Background(), uid, req)
		rej := decodeRejection(t, out.ResponseJSON)
		if rej.Reason != protocol.ReasonInvalidRequest {
			t.Fatalf("req %+v: expected INVALID_REQUEST, got %q", req, rej.Reason)
		}
	}
}

func TestServiceReplayCooldownAndRedisFailClosed(t *testing.T) {
	uid := uuid.New()

	// Replay returns cached ACK directly.
	cachedAck := `{"type":"capture_ack","clientReqId":"r1","seq":9,"blockId":1,"version":2,"lockedUntilMs":1234,"cooldownMs":600,"serverTimeMs":1000}`
	svc := NewService(&fakeRepo{}, &fakeGuard{
		acqRes: rediscoord.AcquireResult{Status: rediscoord.AcquireReplay, Payload: cachedAck},
	}, &fakePublisher{}, nil)
	out := svc.HandleCapture(context.Background(), uid, protocol.CaptureRequest{ClientReqID: "r1", BlockID: 1, ExpectedVersion: 1})
	if !out.Accepted || string(out.ResponseJSON) != cachedAck {
		t.Fatalf("expected cached replay ACK, got accepted=%v json=%s", out.Accepted, string(out.ResponseJSON))
	}

	// Cooldown maps retryAfterMs.
	svcCD := NewService(&fakeRepo{}, &fakeGuard{
		acqRes: rediscoord.AcquireResult{Status: rediscoord.AcquireCooldown, RetryAfterMs: 420},
	}, &fakePublisher{}, nil)
	rej := decodeRejection(t, svcCD.HandleCapture(context.Background(), uid, protocol.CaptureRequest{ClientReqID: "r2", BlockID: 1, ExpectedVersion: 1}).ResponseJSON)
	if rej.Reason != protocol.ReasonCooldown || rej.RetryAfterMs != 420 {
		t.Fatalf("expected COOLDOWN 420ms, got %+v", rej)
	}

	// Redis error fails closed with SERVER_BUSY.
	svcBusy := NewService(&fakeRepo{}, &fakeGuard{acqErr: errors.New("redis down")}, &fakePublisher{}, nil)
	rejBusy := decodeRejection(t, svcBusy.HandleCapture(context.Background(), uid, protocol.CaptureRequest{ClientReqID: "r3", BlockID: 1, ExpectedVersion: 1}).ResponseJSON)
	if rejBusy.Reason != protocol.ReasonServerBusy {
		t.Fatalf("expected SERVER_BUSY on redis error, got %+v", rejBusy)
	}
}

func TestServiceDBErrorFinalizesRetryableError(t *testing.T) {
	guard := &fakeGuard{acqRes: rediscoord.AcquireResult{Status: rediscoord.AcquireOK}}
	svc := NewService(&fakeRepo{err: errors.New("db timeout")}, guard, &fakePublisher{}, nil)

	out := svc.HandleCapture(context.Background(), uuid.New(), protocol.CaptureRequest{ClientReqID: "r1", BlockID: 1, ExpectedVersion: 0})
	rej := decodeRejection(t, out.ResponseJSON)
	if rej.Reason != protocol.ReasonServerBusy {
		t.Fatalf("expected SERVER_BUSY, got %+v", rej)
	}
	if guard.finalizeCnt != 1 || guard.lastOutcome != rediscoord.OutcomeError {
		t.Fatalf("expected ERROR finalize, got cnt=%d outcome=%s", guard.finalizeCnt, guard.lastOutcome)
	}
}

func TestServiceCommitReturnsAckEvenIfPublishFailsAndUsesFreshActor(t *testing.T) {
	uid := uuid.New()
	guard := &fakeGuard{acqRes: rediscoord.AcquireResult{Status: rediscoord.AcquireOK}}
	pub := &fakePublisher{err: errors.New("pubsub flap")}
	repo := &fakeRepo{
		res: CaptureDBResult{
			Status:         "OK",
			ServerTimeMs:   5000,
			Seq:            42,
			NewVersion:     3,
			NewLockedUntil: 10000,
			EventAtMs:      5000,
			Actor:          protocol.UserDTO{ID: uid.String(), DisplayName: "FreshName", Color: "#C94A38"},
		},
	}

	svc := NewService(repo, guard, pub, nil)
	out := svc.HandleCapture(context.Background(), uid, protocol.CaptureRequest{ClientReqID: "r-ok", BlockID: 7, ExpectedVersion: 2})
	if !out.Accepted {
		t.Fatalf("expected Accepted=true even when publish fails, got %s", string(out.ResponseJSON))
	}
	if guard.lastOutcome != rediscoord.OutcomeSuccess {
		t.Fatalf("expected SUCCESS finalize, got %s", guard.lastOutcome)
	}

	// Verify fresh Actor name appears in published delta when publish succeeds.
	pubOK := &fakePublisher{}
	svcOK := NewService(repo, guard, pubOK, nil)
	_ = svcOK.HandleCapture(context.Background(), uid, protocol.CaptureRequest{ClientReqID: "r-ok2", BlockID: 7, ExpectedVersion: 2})
	if len(pubOK.events) != 1 {
		t.Fatalf("expected 1 published event, got %d", len(pubOK.events))
	}
	var delta protocol.DeltaMessage
	if err := json.Unmarshal(pubOK.events[0].Payload, &delta); err != nil {
		t.Fatalf("decode delta: %v", err)
	}
	if delta.Owner.DisplayName != "FreshName" {
		t.Fatalf("expected fresh actor name in delta, got %q", delta.Owner.DisplayName)
	}
}
