package ws

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/rediscoord"
	"github.com/shankywho/turf/backend/internal/session"
)

const (
	clientSendBufferSize    = 256
	clientHandshakeQueueCap = 512
	clientReadLimitBytes    = 4096
	clientWriteTimeout      = 5 * time.Second
	clientPingInterval      = 25 * time.Second

	// Per-connection rate limit token bucket (10 msgs/sec, burst 20).
	msgRatePerSec = 10.0
	msgBurst      = 20.0
)

type queuedBusMsg struct {
	kind    string
	seq     int64
	payload []byte
}

type tokenBucket struct {
	tokens   float64
	lastTime time.Time
}

func newTokenBucket(now time.Time) tokenBucket {
	return tokenBucket{tokens: msgBurst, lastTime: now}
}

func (tb *tokenBucket) allow(now time.Time) bool {
	elapsed := now.Sub(tb.lastTime).Seconds()
	tb.lastTime = now
	if elapsed > 0 {
		tb.tokens += elapsed * msgRatePerSec
		if tb.tokens > msgBurst {
			tb.tokens = msgBurst
		}
	}
	if tb.tokens < 1.0 {
		return false
	}
	tb.tokens -= 1.0
	return true
}

type client struct {
	id   string
	conn *websocket.Conn
	hub  *Hub

	send chan []byte

	mu          sync.Mutex
	user        *protocol.UserDTO
	handshaking bool
	overflowed  bool
	queue       []queuedBusMsg
	closeOnce   sync.Once
}

func newClient(hub *Hub, conn *websocket.Conn) *client {
	return &client{
		id:          uuid.NewString(),
		conn:        conn,
		hub:         hub,
		send:        make(chan []byte, clientSendBufferSize),
		handshaking: true,
		queue:       make([]queuedBusMsg, 0, 32),
	}
}

func (c *client) presenceMember() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.user != nil {
		return rediscoord.UserMember(c.user.ID, c.id)
	}
	return rediscoord.SpectatorMember(c.id)
}

func (c *client) currentUser() *protocol.UserDTO {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.user == nil {
		return nil
	}
	cp := *c.user
	return &cp
}

func (c *client) setUser(u *protocol.UserDTO) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if u == nil {
		c.user = nil
		return
	}
	cp := *u
	c.user = &cp
}

func (c *client) enqueueSend(data []byte) bool {
	select {
	case c.send <- data:
		return true
	default:
		return false
	}
}

func (c *client) close(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		_ = c.conn.Close(code, reason)
	})
}

func (c *client) writePump(ctx context.Context) {
	ticker := time.NewTicker(clientPingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-c.send:
			if !ok {
				return
			}
			wCtx, cancel := context.WithTimeout(ctx, clientWriteTimeout)
			err := c.conn.Write(wCtx, websocket.MessageText, msg)
			cancel()
			if err != nil {
				c.close(websocket.StatusNormalClosure, "write failed")
				return
			}
		case <-ticker.C:
			pCtx, cancel := context.WithTimeout(ctx, clientWriteTimeout)
			err := c.conn.Ping(pCtx)
			cancel()
			if err != nil {
				c.close(websocket.StatusNormalClosure, "ping failed")
				return
			}
		}
	}
}

func (c *client) readPump(ctx context.Context) {
	c.conn.SetReadLimit(clientReadLimitBytes)
	limiter := newTokenBucket(time.Now())

	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			return
		}

		if !limiter.allow(time.Now()) {
			c.close(websocket.StatusPolicyViolation, "rate limit exceeded")
			return
		}

		var env protocol.ClientEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			c.sendJSON(protocol.ErrorMessage{
				Type:    protocol.TypeError,
				Code:    protocol.ReasonInvalidRequest,
				Message: "invalid JSON frame",
			})
			continue
		}

		switch env.Type {
		case protocol.TypePing:
			var req protocol.PingRequest
			if err := json.Unmarshal(data, &req); err != nil {
				c.sendJSON(protocol.ErrorMessage{
					Type:    protocol.TypeError,
					Code:    protocol.ReasonInvalidRequest,
					Message: "invalid ping frame",
				})
				continue
			}
			c.sendJSON(protocol.PongMessage{
				Type:         protocol.TypePong,
				T:            req.T,
				ServerTimeMs: time.Now().UnixMilli(),
			})

		case protocol.TypeAuth:
			var req protocol.AuthRequest
			if err := json.Unmarshal(data, &req); err != nil || req.Token == "" {
				c.sendJSON(protocol.AuthErrorMessage{
					Type:    protocol.TypeAuthError,
					Code:    protocol.ReasonUnauthenticated,
					Message: "missing token",
				})
				continue
			}
			c.handleAuth(ctx, req.Token)

		case protocol.TypeCapture:
			var req protocol.CaptureRequest
			if err := json.Unmarshal(data, &req); err != nil {
				c.sendJSON(protocol.CaptureRejectedMessage{
					Type:         protocol.TypeCaptureRejected,
					Reason:       protocol.ReasonInvalidRequest,
					ServerTimeMs: time.Now().UnixMilli(),
				})
				continue
			}
			u := c.currentUser()
			if u == nil {
				c.sendJSON(protocol.CaptureRejectedMessage{
					Type:         protocol.TypeCaptureRejected,
					ClientReqID:  req.ClientReqID,
					BlockID:      req.BlockID,
					Reason:       protocol.ReasonUnauthenticated,
					ServerTimeMs: time.Now().UnixMilli(),
				})
				continue
			}
			uid, err := uuid.Parse(u.ID)
			if err != nil {
				c.sendJSON(protocol.CaptureRejectedMessage{
					Type:         protocol.TypeCaptureRejected,
					ClientReqID:  req.ClientReqID,
					BlockID:      req.BlockID,
					Reason:       protocol.ReasonUnauthenticated,
					ServerTimeMs: time.Now().UnixMilli(),
				})
				continue
			}

			// Handle capture asynchronously so ping/pong frames stay responsive while
			// Redis inflight guards enforce per-user serialization.
			go func(reqCopy protocol.CaptureRequest, actorID uuid.UUID) {
				out := c.hub.captures.HandleCapture(ctx, actorID, reqCopy)
				if !c.enqueueSend(out.ResponseJSON) {
					c.hub.dropSlow(c)
				}
			}(req, uid)

		default:
			c.sendJSON(protocol.ErrorMessage{
				Type:    protocol.TypeError,
				Code:    protocol.ReasonInvalidRequest,
				Message: "unknown message type",
			})
		}
	}
}

func (c *client) handleAuth(ctx context.Context, rawToken string) {
	u, err := c.hub.sessions.GetByToken(ctx, rawToken)
	if err != nil {
		code := protocol.ReasonUnauthenticated
		msg := "invalid session token"
		if !errors.Is(err, session.ErrNotFound) {
			code = protocol.ReasonServerBusy
			msg = "session lookup failed"
		}
		c.sendJSON(protocol.AuthErrorMessage{
			Type:    protocol.TypeAuthError,
			Code:    code,
			Message: msg,
		})
		return
	}

	dto := protocol.UserDTO{
		ID:          u.ID.String(),
		DisplayName: u.DisplayName,
		Color:       u.ColorHex,
	}
	c.setUser(&dto)

	if c.hub.presence != nil {
		pCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := c.hub.presence.Promote(pCtx, c.id, dto.ID); err != nil && c.hub.logger != nil {
			c.hub.logger.Warn("failed to promote presence", "error", err, "user_id", dto.ID)
		}
		cancel()
		c.hub.triggerPresenceCheck()
	}

	c.sendJSON(protocol.AuthOKMessage{
		Type:       protocol.TypeAuthOK,
		User:       dto,
		CooldownMs: protocol.CooldownDuration.Milliseconds(),
	})
}

func (c *client) sendJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	if !c.enqueueSend(data) {
		c.hub.dropSlow(c)
	}
}
