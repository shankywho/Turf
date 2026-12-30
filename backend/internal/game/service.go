package game

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/rediscoord"
)

const (
	maxClientReqIDLen = 64
	captureDBTimeout  = 3 * time.Second
	finalizeTimeout   = 2 * time.Second
)

// BoardRepo is the minimal repository contract needed by Service.
type BoardRepo interface {
	CaptureBlock(ctx context.Context, actorID uuid.UUID, blockID int, expectedVersion int64) (CaptureDBResult, error)
}

// CaptureGuard is the minimal Redis guard contract needed by Service.
type CaptureGuard interface {
	Acquire(ctx context.Context, userID, reqID, leaseToken string) (rediscoord.AcquireResult, error)
	Finalize(ctx context.Context, userID, reqID, leaseToken, outcome, idemJSON string) error
}

// EventPublisher publishes internal BusEvents (e.g., to Redis Pub/Sub).
type EventPublisher interface {
	Publish(ctx context.Context, ev protocol.BusEvent) error
}

// CaptureOutcome contains the pre-serialized JSON response frame to send back to the caller.
type CaptureOutcome struct {
	ResponseJSON []byte
	Accepted     bool
}

// Service coordinates Redis idempotency/cooldown guards, atomic Postgres captures,
// and best-effort event publication.
type Service struct {
	repo   BoardRepo
	guard  CaptureGuard
	bus    EventPublisher
	logger *slog.Logger
	nowFn  func() time.Time
}

// NewService constructs a capture Service.
func NewService(repo BoardRepo, guard CaptureGuard, bus EventPublisher, logger *slog.Logger) *Service {
	return &Service{
		repo:   repo,
		guard:  guard,
		bus:    bus,
		logger: logger,
		nowFn:  time.Now,
	}
}

// HandleCapture validates, guards, executes, finalizes, and publishes a capture request.
func (s *Service) HandleCapture(ctx context.Context, userID uuid.UUID, req protocol.CaptureRequest) CaptureOutcome {
	nowMs := s.nowFn().UnixMilli()

	if !isValidClientReqID(req.ClientReqID) ||
		req.BlockID < 0 || req.BlockID >= protocol.TotalBlocks ||
		req.ExpectedVersion < 0 {
		return marshalRejection(req.ClientReqID, req.BlockID, protocol.ReasonInvalidRequest, nil, 0, nowMs)
	}

	uidStr := userID.String()
	leaseToken := uuid.NewString()

	acq, err := s.guard.Acquire(ctx, uidStr, req.ClientReqID, leaseToken)
	if err != nil {
		if s.logger != nil {
			s.logger.Error("capture guard acquire failed", "error", err, "user_id", uidStr)
		}
		return marshalRejection(req.ClientReqID, req.BlockID, protocol.ReasonServerBusy, nil, 0, nowMs)
	}

	switch acq.Status {
	case rediscoord.AcquireReplay:
		return CaptureOutcome{
			ResponseJSON: []byte(acq.Payload),
			Accepted:     isAckJSON(acq.Payload),
		}
	case rediscoord.AcquireInProgress, rediscoord.AcquireInFlight:
		return marshalRejection(req.ClientReqID, req.BlockID, protocol.ReasonInFlight, nil, 0, nowMs)
	case rediscoord.AcquireCooldown:
		return marshalRejection(req.ClientReqID, req.BlockID, protocol.ReasonCooldown, nil, acq.RetryAfterMs, nowMs)
	case rediscoord.AcquireOK:
		// proceed to DB
	default:
		return marshalRejection(req.ClientReqID, req.BlockID, protocol.ReasonServerBusy, nil, 0, nowMs)
	}

	dbCtx, cancel := context.WithTimeout(ctx, captureDBTimeout)
	res, err := s.repo.CaptureBlock(dbCtx, userID, req.BlockID, req.ExpectedVersion)
	cancel()

	if err != nil {
		if s.logger != nil {
			s.logger.Error("capture db error", "error", err, "user_id", uidStr, "block_id", req.BlockID)
		}
		s.finalizeDetached(uidStr, req.ClientReqID, leaseToken, rediscoord.OutcomeError, "")
		return marshalRejection(req.ClientReqID, req.BlockID, protocol.ReasonServerBusy, nil, 0, s.nowFn().UnixMilli())
	}

	if res.Status == "OK" {
		ack := protocol.CaptureAckMessage{
			Type:          protocol.TypeCaptureAck,
			ClientReqID:   req.ClientReqID,
			Seq:           res.Seq,
			BlockID:       req.BlockID,
			Version:       res.NewVersion,
			LockedUntilMs: res.NewLockedUntil,
			CooldownMs:    protocol.CooldownDuration.Milliseconds(),
			ServerTimeMs:  res.ServerTimeMs,
		}
		ackBytes, _ := json.Marshal(ack)

		// Finalize BEFORE publishing so retries immediately replay the ACK and cooldown is armed.
		s.finalizeDetached(uidStr, req.ClientReqID, leaseToken, rediscoord.OutcomeSuccess, string(ackBytes))

		if s.bus != nil {
			delta := protocol.DeltaMessage{
				Type:          protocol.TypeDelta,
				Seq:           res.Seq,
				BlockID:       req.BlockID,
				Owner:         res.Actor,
				PrevOwnerID:   res.PrevOwnerID,
				Version:       res.NewVersion,
				LockedUntilMs: res.NewLockedUntil,
				AtMs:          res.EventAtMs,
			}
			if ev, evErr := protocol.NewBusEvent(protocol.BusKindDelta, delta.Seq, delta); evErr == nil {
				pubCtx, pubCancel := context.WithTimeout(context.Background(), 2*time.Second)
				if pubErr := s.bus.Publish(pubCtx, ev); pubErr != nil && s.logger != nil {
					s.logger.Error("failed to publish committed delta", "error", pubErr, "seq", delta.Seq)
				}
				pubCancel()
			}
		}

		return CaptureOutcome{
			ResponseJSON: ackBytes,
			Accepted:     true,
		}
	}

	rej := protocol.CaptureRejectedMessage{
		Type:         protocol.TypeCaptureRejected,
		ClientReqID:  req.ClientReqID,
		BlockID:      req.BlockID,
		Reason:       res.Status,
		Current:      res.Current,
		RetryAfterMs: res.RetryAfterMs,
		ServerTimeMs: res.ServerTimeMs,
	}
	rejBytes, _ := json.Marshal(rej)
	s.finalizeDetached(uidStr, req.ClientReqID, leaseToken, rediscoord.OutcomeConflict, string(rejBytes))

	return CaptureOutcome{
		ResponseJSON: rejBytes,
		Accepted:     false,
	}
}

func (s *Service) finalizeDetached(userID, reqID, leaseToken, outcome, idemJSON string) {
	finCtx, cancel := context.WithTimeout(context.Background(), finalizeTimeout)
	defer cancel()
	if err := s.guard.Finalize(finCtx, userID, reqID, leaseToken, outcome, idemJSON); err != nil && s.logger != nil {
		s.logger.Error("capture guard finalize failed", "error", err, "user_id", userID, "outcome", outcome)
	}
}

func marshalRejection(reqID string, blockID int, reason string, current *protocol.BlockStateDTO, retryAfterMs, serverTimeMs int64) CaptureOutcome {
	msg := protocol.CaptureRejectedMessage{
		Type:         protocol.TypeCaptureRejected,
		ClientReqID:  reqID,
		BlockID:      blockID,
		Reason:       reason,
		Current:      current,
		RetryAfterMs: retryAfterMs,
		ServerTimeMs: serverTimeMs,
	}
	raw, _ := json.Marshal(msg)
	return CaptureOutcome{
		ResponseJSON: raw,
		Accepted:     false,
	}
}

func isValidClientReqID(id string) bool {
	if id == "" || len(id) > maxClientReqIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c < 0x21 || c > 0x7E {
			return false
		}
	}
	return true
}

func isAckJSON(raw string) bool {
	var env struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return false
	}
	return env.Type == protocol.TypeCaptureAck
}
