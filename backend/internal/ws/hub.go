package ws

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/shankywho/turf/backend/internal/game"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/session"
)

const (
	presenceHeartbeatInterval = 15 * time.Second
	presenceBroadcastInterval = 1 * time.Second
	maxHandshakeAttempts      = 2
)

// SnapshotLoader loads an authoritative MVCC snapshot and current sequence.
type SnapshotLoader interface {
	LoadSnapshot(ctx context.Context, selfID *uuid.UUID) (game.SnapshotData, error)
	CurrentSeq(ctx context.Context) (int64, error)
}

// CaptureHandler processes authenticated capture requests.
type CaptureHandler interface {
	HandleCapture(ctx context.Context, userID uuid.UUID, req protocol.CaptureRequest) game.CaptureOutcome
}

// SessionResolver resolves opaque bearer tokens into users.
type SessionResolver interface {
	GetByToken(ctx context.Context, rawToken string) (session.User, error)
}

// PresenceStore abstracts Redis presence tracking for hub tests and production.
type PresenceStore interface {
	Heartbeat(ctx context.Context, member string) error
	Promote(ctx context.Context, connID, userID string) error
	Remove(ctx context.Context, member string) error
	Count(ctx context.Context) (int, error)
}

// HubConfig holds dependencies for constructing a Hub.
type HubConfig struct {
	AllowedOrigins []string
	Snapshots      SnapshotLoader
	Captures       CaptureHandler
	Sessions       SessionResolver
	Presence       PresenceStore
	IsBusReady     func() bool
	Logger         *slog.Logger
}

// Hub manages WebSocket clients, subscribe-before-snapshot handshakes, broadcasts,
// slow-client eviction, and presence heartbeats.
type Hub struct {
	allowedOrigins []string
	snapshots      SnapshotLoader
	captures       CaptureHandler
	sessions       SessionResolver
	presence       PresenceStore
	isBusReady     func() bool
	logger         *slog.Logger

	mu      sync.RWMutex
	clients map[*client]struct{}

	lastCount       atomic.Int64
	presenceDirtyCh chan struct{}
}

// NewHub constructs a Hub.
func NewHub(cfg HubConfig) *Hub {
	readyFn := cfg.IsBusReady
	if readyFn == nil {
		readyFn = func() bool { return true }
	}
	h := &Hub{
		allowedOrigins:  cfg.AllowedOrigins,
		snapshots:       cfg.Snapshots,
		captures:        cfg.Captures,
		sessions:        cfg.Sessions,
		presence:        cfg.Presence,
		isBusReady:      readyFn,
		logger:          cfg.Logger,
		clients:         make(map[*client]struct{}),
		presenceDirtyCh: make(chan struct{}, 1),
	}
	h.lastCount.Store(-1)
	return h
}

// ServeWS upgrades valid WebSocket requests and executes the subscribe-before-snapshot handshake.
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	if !CheckOrigin(r, h.allowedOrigins) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "origin not allowed"})
		return
	}

	if !h.isBusReady() {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "event bus unavailable"})
		return
	}

	// InsecureSkipVerify is safe here because exact Origin matching against ALLOWED_ORIGINS
	// was strictly enforced immediately above by CheckOrigin.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}

	c := newClient(h, conn)
	h.register(c)
	defer h.unregister(c)

	if h.presence != nil {
		pCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := h.presence.Heartbeat(pCtx, c.presenceMember()); err != nil && h.logger != nil {
			h.logger.Warn("initial presence heartbeat failed", "error", err)
		}
		cancel()
		h.triggerPresenceCheck()
	}

	connCtx, cancelConn := context.WithCancel(r.Context())
	defer cancelConn()

	// Start writePump early so snapshot & buffered deltas flush cleanly in order.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.writePump(connCtx)
	}()

	if !h.completeSnapshotHandshake(connCtx, c) {
		cancelConn()
		wg.Wait()
		return
	}

	c.readPump(connCtx)
	cancelConn()
	wg.Wait()
}

func (h *Hub) register(c *client) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
}

func (h *Hub) unregister(c *client) {
	h.mu.Lock()
	_, exists := h.clients[c]
	if exists {
		delete(h.clients, c)
	}
	h.mu.Unlock()

	c.close(websocket.StatusNormalClosure, "closed")

	if exists && h.presence != nil {
		member := c.presenceMember()
		pCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := h.presence.Remove(pCtx, member); err != nil && h.logger != nil {
			h.logger.Warn("presence remove failed", "error", err)
		}
		cancel()
		h.triggerPresenceCheck()
	}
}

func (h *Hub) completeSnapshotHandshake(ctx context.Context, c *client) bool {
	for attempt := 0; attempt < maxHandshakeAttempts; attempt++ {
		snapCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		snap, err := h.snapshots.LoadSnapshot(snapCtx, nil)
		cancel()
		if err != nil {
			if h.logger != nil {
				h.logger.Error("failed to load snapshot for ws client", "error", err)
			}
			c.close(websocket.StatusInternalError, "snapshot unavailable")
			return false
		}

		onlineCount := h.readOnlineCount(ctx)

		snapMsg := protocol.SnapshotMessage{
			Type:         protocol.TypeSnapshot,
			Seq:          snap.Seq,
			ServerTimeMs: snap.ServerTimeMs,
			Self:         snap.Self,
			Rules:        protocol.DefaultRules(),
			Users:        snap.Users,
			Blocks:       snap.Blocks,
			OnlineCount:  onlineCount,
		}
		snapBytes, err := json.Marshal(snapMsg)
		if err != nil {
			c.close(websocket.StatusInternalError, "snapshot marshal error")
			return false
		}

		h.mu.Lock()
		c.mu.Lock()
		if c.overflowed {
			// Reset buffer and retry snapshot once.
			c.overflowed = false
			c.queue = c.queue[:0]
			c.mu.Unlock()
			h.mu.Unlock()
			continue
		}

		if !c.enqueueSend(snapBytes) {
			c.mu.Unlock()
			h.mu.Unlock()
			c.close(websocket.StatusTryAgainLater, "client send buffer full")
			return false
		}

		// Flush buffered messages received mid-snapshot; skip deltas already covered by snapshot.seq.
		for _, qm := range c.queue {
			if qm.kind == protocol.BusKindDelta && qm.seq <= snap.Seq {
				continue
			}
			if !c.enqueueSend(qm.payload) {
				c.mu.Unlock()
				h.mu.Unlock()
				c.close(websocket.StatusTryAgainLater, "client send buffer full")
				return false
			}
		}

		c.queue = nil
		c.handshaking = false
		c.mu.Unlock()
		h.mu.Unlock()
		return true
	}

	c.close(websocket.StatusTryAgainLater, "snapshot handshake overflow")
	return false
}

// HandleBusEvent delivers an incoming Redis Pub/Sub event to live clients and buffers
// it for handshaking clients to prevent lost deltas during snapshot loading.
func (h *Hub) HandleBusEvent(ev protocol.BusEvent) {
	if len(ev.Payload) == 0 {
		return
	}

	var updatedUser *protocol.UserDTO
	if ev.Kind == protocol.BusKindProfileUpdated {
		var pm protocol.ProfileUpdatedMessage
		if err := json.Unmarshal(ev.Payload, &pm); err == nil {
			updatedUser = &pm.User
		}
	}

	h.mu.RLock()
	var slow []*client
	for c := range h.clients {
		if updatedUser != nil {
			if cur := c.currentUser(); cur != nil && cur.ID == updatedUser.ID {
				c.setUser(updatedUser)
			}
		}

		c.mu.Lock()
		if c.handshaking {
			if len(c.queue) >= clientHandshakeQueueCap {
				c.overflowed = true
			} else {
				c.queue = append(c.queue, queuedBusMsg{
					kind:    ev.Kind,
					seq:     ev.Seq,
					payload: ev.Payload,
				})
			}
			c.mu.Unlock()
			continue
		}
		c.mu.Unlock()

		if !c.enqueueSend(ev.Payload) {
			slow = append(slow, c)
		}
	}
	h.mu.RUnlock()

	for _, c := range slow {
		h.dropSlow(c)
	}
}

// BroadcastJSON marshals v and sends it non-blockingly to all live clients.
func (h *Hub) BroadcastJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}

	h.mu.RLock()
	var slow []*client
	for c := range h.clients {
		c.mu.Lock()
		hs := c.handshaking
		c.mu.Unlock()
		if hs {
			continue
		}
		if !c.enqueueSend(data) {
			slow = append(slow, c)
		}
	}
	h.mu.RUnlock()

	for _, c := range slow {
		h.dropSlow(c)
	}
}

// OnBusReconnect reads the current board sequence and broadcasts resync_check so clients
// can recover any deltas missed during a Redis Pub/Sub flap via GET /api/events.
func (h *Hub) OnBusReconnect(ctx context.Context) {
	rCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	seq, err := h.snapshots.CurrentSeq(rCtx)
	if err != nil {
		if h.logger != nil {
			h.logger.Warn("failed to read current_seq on bus reconnect", "error", err)
		}
		return
	}

	h.BroadcastJSON(protocol.ResyncCheckMessage{
		Type:       protocol.TypeResyncCheck,
		CurrentSeq: seq,
	})
}

// RunPresenceLoop refreshes active connection heartbeats every 15s and broadcasts
// online count updates at most once per second when the count changes.
func (h *Hub) RunPresenceLoop(ctx context.Context) {
	if h.presence == nil {
		<-ctx.Done()
		return
	}

	hbTicker := time.NewTicker(presenceHeartbeatInterval)
	defer hbTicker.Stop()

	bcTicker := time.NewTicker(presenceBroadcastInterval)
	defer bcTicker.Stop()

	dirty := false

	for {
		select {
		case <-ctx.Done():
			return
		case <-h.presenceDirtyCh:
			dirty = true
		case <-hbTicker.C:
			h.refreshHeartbeats(ctx)
			dirty = true
		case <-bcTicker.C:
			if !dirty {
				continue
			}
			dirty = false
			cnt, err := h.presence.Count(ctx)
			if err != nil {
				if h.logger != nil {
					h.logger.Warn("presence count failed", "error", err)
				}
				continue
			}
			prev := h.lastCount.Swap(int64(cnt))
			if prev != int64(cnt) {
				h.BroadcastJSON(protocol.PresenceMessage{
					Type:        protocol.TypePresence,
					OnlineCount: cnt,
				})
			}
		}
	}
}

func (h *Hub) refreshHeartbeats(ctx context.Context) {
	h.mu.RLock()
	members := make([]string, 0, len(h.clients))
	for c := range h.clients {
		members = append(members, c.presenceMember())
	}
	h.mu.RUnlock()

	for _, m := range members {
		if ctx.Err() != nil {
			return
		}
		pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = h.presence.Heartbeat(pCtx, m)
		cancel()
	}
}

func (h *Hub) readOnlineCount(ctx context.Context) int {
	if h.presence != nil {
		pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		cnt, err := h.presence.Count(pCtx)
		cancel()
		if err == nil {
			return cnt
		}
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

func (h *Hub) triggerPresenceCheck() {
	select {
	case h.presenceDirtyCh <- struct{}{}:
	default:
	}
}

func (h *Hub) dropSlow(c *client) {
	c.close(websocket.StatusTryAgainLater, "slow consumer")
}

// CloseAll closes all connected WebSocket clients cleanly with StatusGoingAway.
func (h *Hub) CloseAll() {
	h.mu.RLock()
	clients := make([]*client, 0, len(h.clients))
	for c := range h.clients {
		clients = append(clients, c)
	}
	h.mu.RUnlock()

	for _, c := range clients {
		c.close(websocket.StatusGoingAway, "server shutting down")
	}
}
