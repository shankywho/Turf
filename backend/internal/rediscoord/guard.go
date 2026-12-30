package rediscoord

import (
	"context"
	"fmt"
	"strconv"

	"github.com/redis/go-redis/v9"
)

const (
	DefaultInflightTTLms = 4000
	DefaultIdemTTLsec    = 60
	DefaultCooldownTTLms = 600
)

// Guard outcomes returned by Acquire.
const (
	AcquireOK         = "ACQUIRED"
	AcquireReplay     = "REPLAY"
	AcquireInProgress = "IN_PROGRESS"
	AcquireCooldown   = "COOLDOWN"
	AcquireInFlight   = "IN_FLIGHT"
)

// Finalize outcomes passed to Finalize.
const (
	OutcomeSuccess  = "SUCCESS"
	OutcomeConflict = "CONFLICT"
	OutcomeError    = "ERROR"
)

// AcquireResult holds the atomic Lua guard decision.
type AcquireResult struct {
	Status       string
	Payload      string // Cached JSON when Status == AcquireReplay
	RetryAfterMs int64  // Positive remaining cooldown when Status == AcquireCooldown
}

var acquireScript = redis.NewScript(`
local idemVal = redis.call('GET', KEYS[3])
if idemVal then
  if idemVal == 'PENDING' then
    return {'IN_PROGRESS', '0'}
  end
  return {'REPLAY', idemVal}
end

local pttl = redis.call('PTTL', KEYS[1])
if pttl > 0 then
  return {'COOLDOWN', tostring(pttl)}
end

if redis.call('EXISTS', KEYS[2]) == 1 then
  return {'IN_FLIGHT', '0'}
end

redis.call('SET', KEYS[2], ARGV[1], 'PX', ARGV[2])
redis.call('SET', KEYS[3], 'PENDING', 'EX', ARGV[3])
return {'ACQUIRED', '0'}
`)

var finalizeScript = redis.NewScript(`
if redis.call('GET', KEYS[2]) == ARGV[1] then
  redis.call('DEL', KEYS[2])
end

if ARGV[2] == 'SUCCESS' then
  redis.call('SET', KEYS[1], '1', 'PX', ARGV[3])
  redis.call('SET', KEYS[3], ARGV[4], 'EX', ARGV[5])
elseif ARGV[2] == 'CONFLICT' then
  redis.call('SET', KEYS[3], ARGV[4], 'EX', ARGV[5])
else
  if redis.call('GET', KEYS[3]) == 'PENDING' then
    redis.call('DEL', KEYS[3])
  end
end
return 1
`)

// Guard coordinates per-user cooldown, in-flight locking, and request idempotency in Redis.
type Guard struct {
	client        *redis.Client
	inflightTTLms int
	idemTTLsec    int
	cooldownTTLms int
}

// NewGuard creates a Guard with the canonical TTLs.
func NewGuard(client *redis.Client) *Guard {
	return &Guard{
		client:        client,
		inflightTTLms: DefaultInflightTTLms,
		idemTTLsec:    DefaultIdemTTLsec,
		cooldownTTLms: DefaultCooldownTTLms,
	}
}

func guardKeys(userID, reqID string) []string {
	// Hash tags keep all keys for a user in the same Redis Cluster slot.
	return []string{
		fmt.Sprintf("cd:{%s}", userID),
		fmt.Sprintf("inflight:{%s}", userID),
		fmt.Sprintf("idem:{%s}:%s", userID, reqID),
	}
}

// Acquire atomically checks idempotency, cooldown, and in-flight lock for userID/reqID.
func (g *Guard) Acquire(ctx context.Context, userID, reqID, leaseToken string) (AcquireResult, error) {
	keys := guardKeys(userID, reqID)
	raw, err := acquireScript.Run(ctx, g.client, keys, leaseToken, g.inflightTTLms, g.idemTTLsec).Slice()
	if err != nil {
		return AcquireResult{}, fmt.Errorf("guard acquire: %w", err)
	}
	if len(raw) != 2 {
		return AcquireResult{}, fmt.Errorf("guard acquire: unexpected response length %d", len(raw))
	}

	status := fmt.Sprint(raw[0])
	val := fmt.Sprint(raw[1])
	res := AcquireResult{Status: status}

	switch status {
	case AcquireReplay:
		res.Payload = val
	case AcquireCooldown:
		ms, convErr := strconv.ParseInt(val, 10, 64)
		if convErr == nil && ms > 0 {
			res.RetryAfterMs = ms
		}
	}
	return res, nil
}

// Finalize releases the in-flight lease (only if leaseToken matches) and applies the outcome.
func (g *Guard) Finalize(ctx context.Context, userID, reqID, leaseToken, outcome, idemJSON string) error {
	keys := guardKeys(userID, reqID)
	err := finalizeScript.Run(ctx, g.client, keys, leaseToken, outcome, g.cooldownTTLms, idemJSON, g.idemTTLsec).Err()
	if err != nil {
		return fmt.Errorf("guard finalize: %w", err)
	}
	return nil
}
