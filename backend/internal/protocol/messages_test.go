package protocol

import (
	"encoding/json"
	"testing"
)

func TestBlockTupleCompactJSON(t *testing.T) {
	claimed := BlockTuple{ID: 42, OwnerIdx: 3, Version: 7, LockedUntilMs: 1735560005000}
	raw, err := json.Marshal(claimed)
	if err != nil {
		t.Fatalf("marshal claimed tuple: %v", err)
	}
	want := `[42,3,7,1735560005000]`
	if string(raw) != want {
		t.Fatalf("expected %s, got %s", want, string(raw))
	}

	var decoded BlockTuple
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal tuple: %v", err)
	}
	if decoded != claimed {
		t.Fatalf("round-trip mismatch: got %+v, want %+v", decoded, claimed)
	}

	unclaimed := BlockTuple{ID: 0, OwnerIdx: -1, Version: 0, LockedUntilMs: 0}
	rawUnclaimed, err := json.Marshal(unclaimed)
	if err != nil {
		t.Fatalf("marshal unclaimed tuple: %v", err)
	}
	if string(rawUnclaimed) != `[0,-1,0,0]` {
		t.Fatalf("expected [0,-1,0,0], got %s", string(rawUnclaimed))
	}
}

func TestEnvelopeAndBusEventRoundTrip(t *testing.T) {
	rawCap := `{"type":"capture","clientReqId":"req-1","blockId":15,"expectedVersion":2}`
	var env ClientEnvelope
	if err := json.Unmarshal([]byte(rawCap), &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	if env.Type != TypeCapture {
		t.Fatalf("expected type %q, got %q", TypeCapture, env.Type)
	}

	var capReq CaptureRequest
	if err := json.Unmarshal([]byte(rawCap), &capReq); err != nil {
		t.Fatalf("unmarshal capture request: %v", err)
	}
	if capReq.ClientReqID != "req-1" || capReq.BlockID != 15 || capReq.ExpectedVersion != 2 {
		t.Fatalf("unexpected capture request: %+v", capReq)
	}

	delta := DeltaMessage{
		Type:          TypeDelta,
		Seq:           99,
		BlockID:       15,
		Owner:         UserDTO{ID: "u-1", DisplayName: "Ada", Color: "#C94A38"},
		PrevOwnerID:   nil,
		Version:       3,
		LockedUntilMs: 1735560005000,
		AtMs:          1735560000000,
	}
	ev, err := NewBusEvent(BusKindDelta, delta.Seq, delta)
	if err != nil {
		t.Fatalf("NewBusEvent error: %v", err)
	}
	evBytes, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal BusEvent: %v", err)
	}
	var evOut BusEvent
	if err := json.Unmarshal(evBytes, &evOut); err != nil {
		t.Fatalf("unmarshal BusEvent: %v", err)
	}
	if evOut.Kind != BusKindDelta || evOut.Seq != 99 {
		t.Fatalf("unexpected BusEvent: %+v", evOut)
	}
	var deltaOut DeltaMessage
	if err := json.Unmarshal(evOut.Payload, &deltaOut); err != nil {
		t.Fatalf("unmarshal delta payload: %v", err)
	}
	if deltaOut.BlockID != 15 || deltaOut.Owner.DisplayName != "Ada" || deltaOut.PrevOwnerID != nil {
		t.Fatalf("unexpected delta payload: %+v", deltaOut)
	}
}
