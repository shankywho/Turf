package game

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shankywho/turf/backend/internal/protocol"
)

func TestComputeRetryAfterMs(t *testing.T) {
	base := time.UnixMilli(10000)
	if got := computeRetryAfterMs(base.Add(2500*time.Millisecond), base); got != 2500 {
		t.Fatalf("expected 2500, got %d", got)
	}
	if got := computeRetryAfterMs(base.Add(-500*time.Millisecond), base); got != 0 {
		t.Fatalf("expected clamped 0, got %d", got)
	}
}

func TestShouldResync(t *testing.T) {
	tests := []struct {
		name       string
		since      int64
		current    int64
		minSeq     int64
		count      int64
		maxCatchup int64
		want       bool
	}{
		{name: "negative since", since: -1, current: 10, minSeq: 1, count: 10, maxCatchup: 500, want: true},
		{name: "since ahead of current", since: 11, current: 10, minSeq: 1, count: 10, maxCatchup: 500, want: true},
		{name: "gap exceeds maxCatchup", since: 0, current: 501, minSeq: 1, count: 501, maxCatchup: 500, want: true},
		{name: "empty table behind current", since: 5, current: 10, minSeq: 0, count: 0, maxCatchup: 500, want: true},
		{name: "pruned past since", since: 4, current: 20, minSeq: 6, count: 15, maxCatchup: 500, want: true},
		{name: "exact boundary minSeq-1 ok", since: 5, current: 20, minSeq: 6, count: 15, maxCatchup: 500, want: false},
		{name: "caught up at current", since: 20, current: 20, minSeq: 6, count: 15, maxCatchup: 500, want: false},
		{name: "empty brand new board", since: 0, current: 0, minSeq: 0, count: 0, maxCatchup: 500, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := shouldResync(tc.since, tc.current, tc.minSeq, tc.count, tc.maxCatchup)
			if got != tc.want {
				t.Fatalf("expected %v, got %v", tc.want, got)
			}
		})
	}
}

func TestBuildSnapshotDTO(t *testing.T) {
	u1 := uuid.New()
	u2 := uuid.New()
	users := []protocol.UserDTO{
		{ID: u1.String(), DisplayName: "Ada", Color: "#C94A38"},
		{ID: u2.String(), DisplayName: "Grace", Color: "#2D6A7B"},
	}
	lockTime := time.UnixMilli(1735560005000)
	raw := []rawBlockRow{
		{id: 0, ownerID: pgtype.UUID{Valid: false}, version: 0, lockedUntil: pgtype.Timestamptz{Valid: false}},
		{id: 1, ownerID: pgtype.UUID{Bytes: u2, Valid: true}, version: 3, lockedUntil: pgtype.Timestamptz{Time: lockTime, Valid: true}},
		{id: 2, ownerID: pgtype.UUID{Bytes: u1, Valid: true}, version: 1, lockedUntil: pgtype.Timestamptz{Valid: false}},
	}

	gotUsers, tuples := buildSnapshotDTO(users, raw)
	if len(gotUsers) != 2 || len(tuples) != 3 {
		t.Fatalf("unexpected lengths: users=%d tuples=%d", len(gotUsers), len(tuples))
	}
	if tuples[0] != (protocol.BlockTuple{ID: 0, OwnerIdx: -1, Version: 0, LockedUntilMs: 0}) {
		t.Fatalf("unexpected unclaimed tuple: %+v", tuples[0])
	}
	if tuples[1] != (protocol.BlockTuple{ID: 1, OwnerIdx: 1, Version: 3, LockedUntilMs: lockTime.UnixMilli()}) {
		t.Fatalf("unexpected claimed tuple: %+v", tuples[1])
	}
	if tuples[2] != (protocol.BlockTuple{ID: 2, OwnerIdx: 0, Version: 1, LockedUntilMs: 0}) {
		t.Fatalf("unexpected unlocked claimed tuple: %+v", tuples[2])
	}
}
