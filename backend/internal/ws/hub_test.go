package ws

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/shankywho/turf/backend/internal/game"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/session"
)

type fakeSnapshots struct {
	seq     int64
	onLoad  func()
	loadErr error
}

func (f *fakeSnapshots) LoadSnapshot(_ context.Context, _ *uuid.UUID) (game.SnapshotData, error) {
	if f.onLoad != nil {
		f.onLoad()
	}
	if f.loadErr != nil {
		return game.SnapshotData{}, f.loadErr
	}
	return game.SnapshotData{
		Seq:          f.seq,
		ServerTimeMs: 1000,
		Users:        []protocol.UserDTO{},
		Blocks:       []protocol.BlockTuple{{ID: 0, OwnerIdx: -1, Version: 0, LockedUntilMs: 0}},
	}, nil
}

func (f *fakeSnapshots) CurrentSeq(_ context.Context) (int64, error) {
	return f.seq, nil
}

type fakeCaptures struct{}

func (fakeCaptures) HandleCapture(_ context.Context, _ uuid.UUID, req protocol.CaptureRequest) game.CaptureOutcome {
	ack := protocol.CaptureAckMessage{
		Type:        protocol.TypeCaptureAck,
		ClientReqID: req.ClientReqID,
		Seq:         6,
		BlockID:     req.BlockID,
		Version:     1,
	}
	b, _ := json.Marshal(ack)
	return game.CaptureOutcome{ResponseJSON: b, Accepted: true}
}

type fakeSessions struct {
	users map[string]session.User
}

func (f *fakeSessions) GetByToken(_ context.Context, raw string) (session.User, error) {
	u, ok := f.users[raw]
	if !ok {
		return session.User{}, session.ErrNotFound
	}
	return u, nil
}

type fakePresence struct {
	mu       sync.Mutex
	promoted []string
}

func (f *fakePresence) Heartbeat(_ context.Context, _ string) error { return nil }
func (f *fakePresence) Promote(_ context.Context, _, userID string) error {
	f.mu.Lock()
	f.promoted = append(f.promoted, userID)
	f.mu.Unlock()
	return nil
}
func (f *fakePresence) Remove(_ context.Context, _ string) error { return nil }
func (f *fakePresence) Count(_ context.Context) (int, error)     { return 1, nil }

func wsURL(srv *httptest.Server) string {
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
}

func dialWS(t *testing.T, srv *httptest.Server, origin string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	conn, _, err := websocket.Dial(ctx, wsURL(srv), &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		t.Fatalf("dial ws failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

func readFrame(t *testing.T, conn *websocket.Conn) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read ws frame failed: %v", err)
	}
	return data
}

func writeJSONFrame(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	b, _ := json.Marshal(v)
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("write ws frame failed: %v", err)
	}
}

func TestCheckOriginExactMatch(t *testing.T) {
	allowed := []string{"https://turf.vercel.app", "http://localhost:5173"}
	cases := []struct {
		origin string
		want   bool
	}{
		{"https://turf.vercel.app", true},
		{"https://turf.vercel.app/", true},
		{"http://localhost:5173", true},
		{"https://evil-turf.vercel.app", false},
		{"https://sub.turf.vercel.app", false},
		{"", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/ws", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if got := CheckOrigin(req, allowed); got != tc.want {
			t.Fatalf("origin %q: expected %v, got %v", tc.origin, tc.want, got)
		}
	}
}

func TestHandshakeBuffersAndFiltersDeltasBySeq(t *testing.T) {
	var hub *Hub
	snaps := &fakeSnapshots{
		seq: 5,
		onLoad: func() {
			// Emit seq 4 (stale), seq 5 (equal), and seq 6 (newer) mid-snapshot.
			for _, seq := range []int64{4, 5, 6} {
				ev, _ := protocol.NewBusEvent(protocol.BusKindDelta, seq, protocol.DeltaMessage{
					Type:    protocol.TypeDelta,
					Seq:     seq,
					BlockID: 0,
				})
				hub.HandleBusEvent(ev)
			}
		},
	}
	hub = NewHub(HubConfig{
		AllowedOrigins: []string{"http://localhost:5173"},
		Snapshots:      snaps,
		Captures:       fakeCaptures{},
		Sessions:       &fakeSessions{users: map[string]session.User{}},
		Presence:       &fakePresence{},
	})

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	conn := dialWS(t, srv, "http://localhost:5173")

	// Frame 1 MUST be snapshot at seq 5.
	var snap protocol.SnapshotMessage
	if err := json.Unmarshal(readFrame(t, conn), &snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snap.Type != protocol.TypeSnapshot || snap.Seq != 5 {
		t.Fatalf("expected snapshot seq=5, got %+v", snap)
	}

	// Frame 2 MUST be ONLY delta seq 6 (4 and 5 skipped).
	var delta protocol.DeltaMessage
	if err := json.Unmarshal(readFrame(t, conn), &delta); err != nil {
		t.Fatalf("decode delta: %v", err)
	}
	if delta.Type != protocol.TypeDelta || delta.Seq != 6 {
		t.Fatalf("expected delta seq=6, got %+v", delta)
	}
}

func TestAuthPromotionAndUnauthenticatedCapture(t *testing.T) {
	u := session.User{ID: uuid.New(), DisplayName: "Ada", ColorHex: "#C94A38"}
	pres := &fakePresence{}
	hub := NewHub(HubConfig{
		AllowedOrigins: []string{"http://localhost:5173"},
		Snapshots:      &fakeSnapshots{seq: 0},
		Captures:       fakeCaptures{},
		Sessions:       &fakeSessions{users: map[string]session.User{"good-tok": u}},
		Presence:       pres,
	})
	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	conn := dialWS(t, srv, "http://localhost:5173")
	_ = readFrame(t, conn) // snapshot

	// Capture before auth -> UNAUTHENTICATED.
	writeJSONFrame(t, conn, protocol.CaptureRequest{
		Type: protocol.TypeCapture, ClientReqID: "r1", BlockID: 1, ExpectedVersion: 0,
	})
	var rej protocol.CaptureRejectedMessage
	if err := json.Unmarshal(readFrame(t, conn), &rej); err != nil {
		t.Fatalf("decode rej: %v", err)
	}
	if rej.Reason != protocol.ReasonUnauthenticated {
		t.Fatalf("expected UNAUTHENTICATED, got %+v", rej)
	}

	// Invalid auth -> auth_error.
	writeJSONFrame(t, conn, protocol.AuthRequest{Type: protocol.TypeAuth, Token: "bad-tok"})
	var authErr protocol.AuthErrorMessage
	if err := json.Unmarshal(readFrame(t, conn), &authErr); err != nil {
		t.Fatalf("decode auth_error: %v", err)
	}
	if authErr.Type != protocol.TypeAuthError {
		t.Fatalf("expected auth_error, got %+v", authErr)
	}

	// Valid auth -> auth_ok and presence promotion.
	writeJSONFrame(t, conn, protocol.AuthRequest{Type: protocol.TypeAuth, Token: "good-tok"})
	var authOK protocol.AuthOKMessage
	if err := json.Unmarshal(readFrame(t, conn), &authOK); err != nil {
		t.Fatalf("decode auth_ok: %v", err)
	}
	if authOK.Type != protocol.TypeAuthOK || authOK.User.ID != u.ID.String() {
		t.Fatalf("unexpected auth_ok: %+v", authOK)
	}
	pres.mu.Lock()
	promotedLen := len(pres.promoted)
	pres.mu.Unlock()
	if promotedLen != 1 {
		t.Fatalf("expected 1 presence promotion, got %d", promotedLen)
	}
}

func TestSlowClientDroppedWithoutBlockingFastClient(t *testing.T) {
	hub := NewHub(HubConfig{
		AllowedOrigins: []string{"http://localhost:5173"},
		Snapshots:      &fakeSnapshots{seq: 1},
		Captures:       fakeCaptures{},
		Sessions:       &fakeSessions{users: map[string]session.User{}},
	})

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	fastConn := dialWS(t, srv, "http://localhost:5173")
	_ = readFrame(t, fastConn) // snapshot

	slowConn := dialWS(t, srv, "http://localhost:5173")
	_ = readFrame(t, slowConn) // snapshot

	// Flood the hub's send buffer: fill slow client's server-side buffer by not reading slowConn.
	for i := 0; i < clientSendBufferSize+100; i++ {
		hub.BroadcastJSON(protocol.PresenceMessage{Type: protocol.TypePresence, OnlineCount: i})
	}

	// Fast client must still receive broadcasts cleanly.
	var got protocol.PresenceMessage
	if err := json.Unmarshal(readFrame(t, fastConn), &got); err != nil {
		t.Fatalf("fast client failed to read broadcast: %v", err)
	}
	if got.Type != protocol.TypePresence {
		t.Fatalf("expected presence frame, got %+v", got)
	}
}

func TestOnBusReconnectBroadcastsResyncCheck(t *testing.T) {
	hub := NewHub(HubConfig{
		AllowedOrigins: []string{"http://localhost:5173"},
		Snapshots:      &fakeSnapshots{seq: 77},
		Captures:       fakeCaptures{},
		Sessions:       &fakeSessions{users: map[string]session.User{}},
	})

	srv := httptest.NewServer(http.HandlerFunc(hub.ServeWS))
	defer srv.Close()

	conn := dialWS(t, srv, "http://localhost:5173")
	_ = readFrame(t, conn) // snapshot

	hub.OnBusReconnect(context.Background())

	var rc protocol.ResyncCheckMessage
	if err := json.Unmarshal(readFrame(t, conn), &rc); err != nil {
		t.Fatalf("decode resync_check: %v", err)
	}
	if rc.Type != protocol.TypeResyncCheck || rc.CurrentSeq != 77 {
		t.Fatalf("expected resync_check currentSeq=77, got %+v", rc)
	}
}

func TestTokenBucketRateLimitTrips(t *testing.T) {
	now := time.Unix(1000, 0)
	tb := newTokenBucket(now)
	for i := 0; i < int(msgBurst); i++ {
		if !tb.allow(now) {
			t.Fatalf("expected burst message %d allowed", i+1)
		}
	}
	if tb.allow(now) {
		t.Fatal("expected message beyond burst to be rejected")
	}
	if !tb.allow(now.Add(150 * time.Millisecond)) {
		t.Fatal("expected token refill after 150ms")
	}
}

func TestServeWSReturns503WhenBusNotReady(t *testing.T) {
	hub := NewHub(HubConfig{
		AllowedOrigins: []string{"http://localhost:5173"},
		Snapshots:      &fakeSnapshots{seq: 0},
		Captures:       fakeCaptures{},
		Sessions:       &fakeSessions{users: map[string]session.User{}},
		IsBusReady:     func() bool { return false },
	})
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	rec := httptest.NewRecorder()
	hub.ServeWS(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when bus not ready, got %d", rec.Code)
	}
}
