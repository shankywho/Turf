package rediscoord

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	PresenceKey = "presence:users"
	PresenceTTL = 45 * time.Second
)

// Presence tracks connected spectators and authenticated multi-tab users in a Redis sorted set.
type Presence struct {
	client *redis.Client
	nowFn  func() time.Time
}

// NewPresence creates a Presence tracker backed by client.
func NewPresence(client *redis.Client) *Presence {
	return &Presence{
		client: client,
		nowFn:  time.Now,
	}
}

// SpectatorMember returns the sorted-set member key for an unauthenticated connection.
func SpectatorMember(connID string) string {
	return "s:" + connID
}

// UserMember returns the sorted-set member key for an authenticated user connection.
func UserMember(userID, connID string) string {
	return fmt.Sprintf("u:%s:%s", userID, connID)
}

// Heartbeat inserts or refreshes member's expiry score.
func (p *Presence) Heartbeat(ctx context.Context, member string) error {
	exp := float64(p.nowFn().Add(PresenceTTL).Unix())
	if err := p.client.ZAdd(ctx, PresenceKey, redis.Z{Score: exp, Member: member}).Err(); err != nil {
		return fmt.Errorf("presence heartbeat: %w", err)
	}
	return nil
}

// Promote atomically swaps a spectator member for an authenticated user member in one pipeline
// so upgrading a connection never double-counts.
func (p *Presence) Promote(ctx context.Context, connID, userID string) error {
	exp := float64(p.nowFn().Add(PresenceTTL).Unix())
	pipe := p.client.Pipeline()
	pipe.ZRem(ctx, PresenceKey, SpectatorMember(connID))
	pipe.ZAdd(ctx, PresenceKey, redis.Z{Score: exp, Member: UserMember(userID, connID)})
	if _, err := pipe.Exec(ctx); err != nil {
		return fmt.Errorf("presence promote: %w", err)
	}
	return nil
}

// Remove deletes member from the presence sorted set.
func (p *Presence) Remove(ctx context.Context, member string) error {
	if err := p.client.ZRem(ctx, PresenceKey, member).Err(); err != nil {
		return fmt.Errorf("presence remove: %w", err)
	}
	return nil
}

// Count prunes expired entries and returns the count of distinct authenticated users
// plus distinct active spectator connections.
func (p *Presence) Count(ctx context.Context) (int, error) {
	nowUnix := p.nowFn().Unix()
	maxScore := strconv.FormatInt(nowUnix, 10)

	pipe := p.client.Pipeline()
	pipe.ZRemRangeByScore(ctx, PresenceKey, "-inf", maxScore)
	membersCmd := pipe.ZRange(ctx, PresenceKey, 0, -1)
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, fmt.Errorf("presence count: %w", err)
	}

	members := membersCmd.Val()
	unique := make(map[string]struct{}, len(members))
	for _, m := range members {
		if strings.HasPrefix(m, "u:") {
			// u:<userID>:<connID> -> collapse tabs by userID
			rest := strings.TrimPrefix(m, "u:")
			if idx := strings.IndexByte(rest, ':'); idx > 0 {
				unique["u:"+rest[:idx]] = struct{}{}
				continue
			}
		}
		unique[m] = struct{}{}
	}
	return len(unique), nil
}
