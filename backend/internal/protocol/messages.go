package protocol

import (
	"encoding/json"
	"fmt"
	"time"
)

// Shared game rules and retention constants.
const (
	BoardWidth       = 40
	BoardHeight      = 25
	TotalBlocks      = 1000
	ShieldDuration   = 5 * time.Second
	CooldownDuration = 600 * time.Millisecond
	MaxCatchupEvents = 500
	RetainedEvents   = 10000
)

// Capture rejection reason codes.
const (
	ReasonUnauthenticated = "UNAUTHENTICATED"
	ReasonInvalidRequest  = "INVALID_REQUEST"
	ReasonCooldown        = "COOLDOWN"
	ReasonInFlight        = "IN_FLIGHT"
	ReasonAlreadyOwned    = "ALREADY_OWNED"
	ReasonLockedByOther   = "LOCKED_BY_OTHER"
	ReasonStaleVersion    = "STALE_VERSION"
	ReasonNotFound        = "NOT_FOUND"
	ReasonConflict        = "CONFLICT"
	ReasonServerBusy      = "SERVER_BUSY"
)

// Wire message type discriminators.
const (
	// Client -> Server
	TypeAuth    = "auth"
	TypeCapture = "capture"
	TypePing    = "ping"

	// Server -> Client
	TypeSnapshot        = "snapshot"
	TypeAuthOK          = "auth_ok"
	TypeAuthError       = "auth_error"
	TypeDelta           = "delta"
	TypeCaptureAck      = "capture_ack"
	TypeCaptureRejected = "capture_rejected"
	TypePresence        = "presence"
	TypeProfileUpdated  = "profile_updated"
	TypeResyncCheck     = "resync_check"
	TypePong            = "pong"
	TypeError           = "error"
)

// Internal Pub/Sub bus event kinds.
const (
	BusKindDelta          = "delta"
	BusKindProfileUpdated = "profile_updated"
	BusKindPresence       = "presence"
)

// UserDTO is the public player representation sent over HTTP and WebSocket.
type UserDTO struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
	Color       string `json:"color"`
}

// RulesDTO describes the active board dimensions and timing rules.
type RulesDTO struct {
	Width      int   `json:"width"`
	Height     int   `json:"height"`
	ShieldMs   int64 `json:"shieldMs"`
	CooldownMs int64 `json:"cooldownMs"`
}

// DefaultRules returns the canonical board RulesDTO.
func DefaultRules() RulesDTO {
	return RulesDTO{
		Width:      BoardWidth,
		Height:     BoardHeight,
		ShieldMs:   ShieldDuration.Milliseconds(),
		CooldownMs: CooldownDuration.Milliseconds(),
	}
}

// BlockStateDTO describes a single block's authoritative state in rejection payloads.
type BlockStateDTO struct {
	Owner         *UserDTO `json:"owner"`
	Version       int64    `json:"version"`
	LockedUntilMs *int64   `json:"lockedUntilMs"`
}

// BlockTuple packs a block row as a compact 4-element JSON array:
// [id, ownerIdx, version, lockedUntilMs]
// where ownerIdx is -1 for unclaimed blocks and lockedUntilMs is 0 when unlocked/unclaimed.
type BlockTuple struct {
	ID            int
	OwnerIdx      int
	Version       int64
	LockedUntilMs int64
}

// MarshalJSON encodes BlockTuple as [id, ownerIdx, version, lockedUntilMs].
func (b BlockTuple) MarshalJSON() ([]byte, error) {
	return json.Marshal([4]int64{int64(b.ID), int64(b.OwnerIdx), b.Version, b.LockedUntilMs})
}

// UnmarshalJSON decodes a 4-element JSON array into BlockTuple.
func (b *BlockTuple) UnmarshalJSON(data []byte) error {
	var arr [4]int64
	if err := json.Unmarshal(data, &arr); err != nil {
		return fmt.Errorf("decode BlockTuple: %w", err)
	}
	b.ID = int(arr[0])
	b.OwnerIdx = int(arr[1])
	b.Version = arr[2]
	b.LockedUntilMs = arr[3]
	return nil
}

// Client -> Server messages

type ClientEnvelope struct {
	Type string `json:"type"`
}

type AuthRequest struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

type CaptureRequest struct {
	Type            string `json:"type"`
	ClientReqID     string `json:"clientReqId"`
	BlockID         int    `json:"blockId"`
	ExpectedVersion int64  `json:"expectedVersion"`
}

type PingRequest struct {
	Type string `json:"type"`
	T    int64  `json:"t"`
}

// Server -> Client messages

type SnapshotMessage struct {
	Type         string       `json:"type"`
	Seq          int64        `json:"seq"`
	ServerTimeMs int64        `json:"serverTimeMs"`
	Self         *UserDTO     `json:"self"`
	Rules        RulesDTO     `json:"rules"`
	Users        []UserDTO    `json:"users"`
	Blocks       []BlockTuple `json:"blocks"`
	OnlineCount  int          `json:"onlineCount"`
}

type AuthOKMessage struct {
	Type       string  `json:"type"`
	User       UserDTO `json:"user"`
	CooldownMs int64   `json:"cooldownMs"`
}

type AuthErrorMessage struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type DeltaMessage struct {
	Type          string  `json:"type"`
	Seq           int64   `json:"seq"`
	BlockID       int     `json:"blockId"`
	Owner         UserDTO `json:"owner"`
	PrevOwnerID   *string `json:"prevOwnerId"`
	Version       int64   `json:"version"`
	LockedUntilMs int64   `json:"lockedUntilMs"`
	AtMs          int64   `json:"atMs"`
}

type CaptureAckMessage struct {
	Type          string `json:"type"`
	ClientReqID   string `json:"clientReqId"`
	Seq           int64  `json:"seq"`
	BlockID       int    `json:"blockId"`
	Version       int64  `json:"version"`
	LockedUntilMs int64  `json:"lockedUntilMs"`
	CooldownMs    int64  `json:"cooldownMs"`
	ServerTimeMs  int64  `json:"serverTimeMs"`
}

type CaptureRejectedMessage struct {
	Type         string         `json:"type"`
	ClientReqID  string         `json:"clientReqId"`
	BlockID      int            `json:"blockId"`
	Reason       string         `json:"reason"`
	Current      *BlockStateDTO `json:"current"`
	RetryAfterMs int64          `json:"retryAfterMs"`
	ServerTimeMs int64          `json:"serverTimeMs"`
}

type PresenceMessage struct {
	Type        string `json:"type"`
	OnlineCount int    `json:"onlineCount"`
}

type ProfileUpdatedMessage struct {
	Type string  `json:"type"`
	User UserDTO `json:"user"`
}

type ResyncCheckMessage struct {
	Type       string `json:"type"`
	CurrentSeq int64  `json:"currentSeq"`
}

type PongMessage struct {
	Type         string `json:"type"`
	T            int64  `json:"t"`
	ServerTimeMs int64  `json:"serverTimeMs"`
}

type ErrorMessage struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// BusEvent is the internal envelope published over Redis Pub/Sub.
type BusEvent struct {
	Kind    string          `json:"kind"`
	Seq     int64           `json:"seq,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

// NewBusEvent marshals payload into a BusEvent with the specified kind and optional seq.
func NewBusEvent(kind string, seq int64, payload any) (BusEvent, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return BusEvent{}, fmt.Errorf("marshal bus event payload: %w", err)
	}
	return BusEvent{
		Kind:    kind,
		Seq:     seq,
		Payload: raw,
	}, nil
}
