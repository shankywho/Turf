package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/shankywho/turf/backend/internal/db"
	"github.com/shankywho/turf/backend/internal/game"
	httpapi "github.com/shankywho/turf/backend/internal/http"
	"github.com/shankywho/turf/backend/internal/protocol"
	"github.com/shankywho/turf/backend/internal/rediscoord"
	"github.com/shankywho/turf/backend/internal/session"
	"github.com/shankywho/turf/backend/internal/ws"
)

const testOrigin = "http://localhost:5173"

type redisPinger struct {
	client *redis.Client
}

func (r redisPinger) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

type replica struct {
	name      string
	server    *httptest.Server
	hub       *ws.Hub
	bus       *rediscoord.RedisBus
	presence  *rediscoord.Presence
	repo      *game.Repository
	sessions  *session.Store
	cancelBG  context.CancelFunc
	bgWG      sync.WaitGroup
}

func startReplica(t *testing.T, name string, pool *pgxpool.Pool, redisClient *redis.Client) *replica {
	t.Helper()

	store := session.NewStore(pool)
	repo := game.NewRepository(pool)
	guard := rediscoord.NewGuard(redisClient)
	bus := rediscoord.NewRedisBus(redisClient, nil)
	presence := rediscoord.NewPresence(redisClient)
	captureSvc := game.NewService(repo, guard, bus, nil)

	hub := ws.NewHub(ws.HubConfig{
		AllowedOrigins: []string{testOrigin},
		Snapshots:      repo,
		Captures:       captureSvc,
		Sessions:       store,
		Presence:       presence,
		IsBusReady:     bus.Ready,
	})

	bgCtx, cancelBG := context.WithCancel(context.Background())
	r := &replica{
		name:     name,
		hub:      hub,
		bus:      bus,
		presence: presence,
		repo:     repo,
		sessions: store,
		cancelBG: cancelBG,
	}

	r.bgWG.Add(1)
	go func() {
		defer r.bgWG.Done()
		_ = bus.Run(bgCtx, hub.HandleBusEvent, func() {
			hub.OnBusReconnect(bgCtx)
		})
	}()

	select {
	case <-bus.ReadyCh():
	case <-time.After(5 * time.Second):
		cancelBG()
		r.bgWG.Wait()
		t.Fatalf("replica %s: redis pubsub bus did not become ready", name)
	}

	r.bgWG.Add(1)
	go func() {
		defer r.bgWG.Done()
		hub.RunPresenceLoop(bgCtx)
	}()

	handlers := httpapi.NewHandlers(store, pool, redisPinger{client: redisClient}, nil)
	handlers.SetEventsStore(repo)
	handlers.SetEventBus(bus, bus.Ready)

	router := httpapi.NewRouter(handlers, httpapi.RouterConfig{
		AllowedOrigins:         []string{testOrigin},
		TrustProxy:             false,
		RateLimitSessionPerMin: 1000,
		RateLimiter:            httpapi.NewRedisRateLimitCounter(redisClient),
		WSHandler:              hub.ServeWS,
	})

	r.server = httptest.NewServer(router)
	return r
}

func (r *replica) stop() {
	r.hub.CloseAll()
	r.cancelBG()
	r.bgWG.Wait()
	r.server.Close()
}

func setupEnv(t *testing.T) (*pgxpool.Pool, *redis.Client, *replica, *replica) {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	redisURL := os.Getenv("TEST_REDIS_URL")
	if dbURL == "" || redisURL == "" {
		t.Skip("TEST_DATABASE_URL and TEST_REDIS_URL must both be set; skipping multi-replica integration test")
	}

	ctx := context.Background()
	pool, err := db.NewPostgresPool(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	redisClient, err := db.NewRedisClient(ctx, redisURL)
	if err != nil {
		t.Fatalf("connect redis: %v", err)
	}
	t.Cleanup(func() { _ = redisClient.Close() })

	if err := db.Migrate(ctx, pool, nil); err != nil {
		t.Fatalf("migrate postgres: %v", err)
	}

	// Reset DB and dedicated test Redis cleanly.
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE board_events;
		UPDATE blocks SET owner_id = NULL, version = 0, captured_at = NULL, locked_until = NULL;
		UPDATE board_meta SET current_seq = 0 WHERE id = 1;
		DELETE FROM users;
	`)
	if err != nil {
		t.Fatalf("reset postgres: %v", err)
	}
	if err := redisClient.FlushDB(ctx).Err(); err != nil {
		t.Fatalf("flush test redis: %v", err)
	}

	repA := startReplica(t, "A", pool, redisClient)
	repB := startReplica(t, "B", pool, redisClient)
	t.Cleanup(func() {
		repA.stop()
		repB.stop()
	})
	return pool, redisClient, repA, repB
}

func dialReplica(t *testing.T, r *replica) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(r.server.URL, "http") + "/ws"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{testOrigin}},
	})
	if err != nil {
		t.Fatalf("dial replica %s failed: %v", r.name, err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })

	// First frame must be snapshot.
	raw := readFrame(t, conn, 5*time.Second)
	var snap protocol.SnapshotMessage
	if err := json.Unmarshal(raw, &snap); err != nil || snap.Type != protocol.TypeSnapshot {
		t.Fatalf("replica %s: expected snapshot first frame, got %s (err=%v)", r.name, string(raw), err)
	}
	return conn
}

func readFrame(t *testing.T, conn *websocket.Conn, timeout time.Duration) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read ws frame failed: %v", err)
	}
	return data
}

func writeFrame(t *testing.T, conn *websocket.Conn, v any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, _ := json.Marshal(v)
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatalf("write ws frame failed: %v", err)
	}
}

func readUntilType(t *testing.T, conn *websocket.Conn, wantType string, timeout time.Duration) []byte {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			t.Fatalf("timed out waiting for ws frame type %q", wantType)
		}
		raw := readFrame(t, conn, rem)
		var env struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &env); err == nil && env.Type == wantType {
			return raw
		}
	}
}

func createSessionHTTP(t *testing.T, r *replica) (protocol.UserDTO, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, r.server.URL+"/api/session", nil)
	req.Header.Set("Origin", testOrigin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/session failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 from POST /api/session, got %d", resp.StatusCode)
	}
	var body struct {
		User  protocol.UserDTO `json:"user"`
		Token string           `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode session response: %v", err)
	}
	return body.User, body.Token
}

func authConn(t *testing.T, conn *websocket.Conn, token string) protocol.UserDTO {
	t.Helper()
	writeFrame(t, conn, protocol.AuthRequest{Type: protocol.TypeAuth, Token: token})
	raw := readUntilType(t, conn, protocol.TypeAuthOK, 5*time.Second)
	var okMsg protocol.AuthOKMessage
	if err := json.Unmarshal(raw, &okMsg); err != nil {
		t.Fatalf("decode auth_ok: %v", err)
	}
	return okMsg.User
}

func TestMultiReplicaConcurrentMigrations(t *testing.T) {
	pool, _, _, _ := setupEnv(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- db.Migrate(ctx, pool, nil)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Migrate failed: %v", err)
		}
	}

	var blockCount int
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM blocks").Scan(&blockCount); err != nil {
		t.Fatalf("count blocks: %v", err)
	}
	if blockCount != protocol.TotalBlocks {
		t.Fatalf("expected 1000 blocks, got %d", blockCount)
	}

	var seq int64
	if err := pool.QueryRow(ctx, "SELECT current_seq FROM board_meta WHERE id = 1").Scan(&seq); err != nil {
		t.Fatalf("read board_meta.current_seq: %v", err)
	}
	if seq != 0 {
		t.Fatalf("expected current_seq=0, got %d", seq)
	}
}

func TestMultiReplicaDeltaProfileAndPresence(t *testing.T) {
	_, _, repA, repB := setupEnv(t)
	ctx := context.Background()

	user1, tok1 := createSessionHTTP(t, repA)
	connA := dialReplica(t, repA)
	connB := dialReplica(t, repB)
	authConn(t, connA, tok1)

	// Client 1 captures #42 on Replica A -> Client 2 on Replica B gets delta via Redis Pub/Sub.
	writeFrame(t, connA, protocol.CaptureRequest{
		Type:            protocol.TypeCapture,
		ClientReqID:     "req-42",
		BlockID:         42,
		ExpectedVersion: 0,
	})
	_ = readUntilType(t, connA, protocol.TypeCaptureAck, 5*time.Second)

	deltaRaw := readUntilType(t, connB, protocol.TypeDelta, 5*time.Second)
	var delta protocol.DeltaMessage
	if err := json.Unmarshal(deltaRaw, &delta); err != nil {
		t.Fatalf("decode delta: %v", err)
	}
	if delta.BlockID != 42 || delta.Version != 1 || delta.Seq != 1 || delta.Owner.ID != user1.ID || delta.Owner.DisplayName != user1.DisplayName {
		t.Fatalf("unexpected cross-replica delta: %+v", delta)
	}

	// PATCH /api/me on Replica A -> Client 2 on Replica B receives profile_updated.
	patchBody := bytes.NewBufferString(`{"displayName":"  Maya  Lin "}`)
	patchReq, _ := http.NewRequest(http.MethodPatch, repA.server.URL+"/api/me", patchBody)
	patchReq.Header.Set("Authorization", "Bearer "+tok1)
	patchReq.Header.Set("Content-Type", "application/json")
	patchResp, err := http.DefaultClient.Do(patchReq)
	if err != nil || patchResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /api/me failed: resp=%v err=%v", patchResp, err)
	}
	_ = patchResp.Body.Close()

	profRaw := readUntilType(t, connB, protocol.TypeProfileUpdated, 5*time.Second)
	var prof protocol.ProfileUpdatedMessage
	if err := json.Unmarshal(profRaw, &prof); err != nil {
		t.Fatalf("decode profile_updated: %v", err)
	}
	if prof.User.ID != user1.ID || prof.User.DisplayName != "Maya Lin" {
		t.Fatalf("unexpected profile_updated: %+v", prof)
	}

	// Idempotent retry after win returns replayed capture_ack (NOT COOLDOWN).
	writeFrame(t, connA, protocol.CaptureRequest{
		Type:            protocol.TypeCapture,
		ClientReqID:     "req-42",
		BlockID:         42,
		ExpectedVersion: 0,
	})
	replayRaw := readUntilType(t, connA, protocol.TypeCaptureAck, 5*time.Second)
	var replay protocol.CaptureAckMessage
	if err := json.Unmarshal(replayRaw, &replay); err != nil {
		t.Fatalf("decode replay ack: %v", err)
	}
	if replay.Seq != 1 || replay.Version != 1 {
		t.Fatalf("unexpected replay ack: %+v", replay)
	}

	seq, err := repA.repo.CurrentSeq(ctx)
	if err != nil || seq != 1 {
		t.Fatalf("expected current_seq unchanged at 1 after replay, got %d err=%v", seq, err)
	}
}

func TestMultiReplicaPresenceAndCooldownAcrossTabs(t *testing.T) {
	_, _, repA, repB := setupEnv(t)
	ctx := context.Background()

	_, tok := createSessionHTTP(t, repA)
	tab1 := dialReplica(t, repA)
	tab2 := dialReplica(t, repB)
	authConn(t, tab1, tok)
	authConn(t, tab2, tok)

	// Same user across 2 replicas counts as 1 distinct online user.
	cnt, err := repA.presence.Count(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("expected presence count=1 for 2 tabs of same user, got %d err=%v", cnt, err)
	}

	// Parallel captures across Replica A & B -> at most 1 succeeds immediately.
	var wg sync.WaitGroup
	results := make(chan string, 2)
	sendCap := func(conn *websocket.Conn, reqID string, blockID int) {
		defer wg.Done()
		writeFrame(t, conn, protocol.CaptureRequest{
			Type:            protocol.TypeCapture,
			ClientReqID:     reqID,
			BlockID:         blockID,
			ExpectedVersion: 0,
		})
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			raw := readFrame(t, conn, time.Until(deadline))
			var env struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &env); err == nil {
				if env.Type == protocol.TypeCaptureAck || env.Type == protocol.TypeCaptureRejected {
					results <- env.Type
					return
				}
			}
		}
		results <- "TIMEOUT"
	}

	wg.Add(2)
	go sendCap(tab1, "tab1-cap", 10)
	go sendCap(tab2, "tab2-cap", 11)
	wg.Wait()
	close(results)

	acks := 0
	rejects := 0
	for r := range results {
		switch r {
		case protocol.TypeCaptureAck:
			acks++
		case protocol.TypeCaptureRejected:
			rejects++
		default:
			t.Fatalf("unexpected capture result: %s", r)
		}
	}
	if acks != 1 || rejects != 1 {
		t.Fatalf("expected 1 ack and 1 rejection across tabs, got acks=%d rejects=%d", acks, rejects)
	}

	// Close Tab 1 -> count stays 1; close Tab 2 -> count drops to 0.
	_ = tab1.Close(websocket.StatusNormalClosure, "bye")
	time.Sleep(150 * time.Millisecond)
	cnt, err = repA.presence.Count(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("expected count=1 after closing tab1, got %d err=%v", cnt, err)
	}

	_ = tab2.Close(websocket.StatusNormalClosure, "bye")
	time.Sleep(150 * time.Millisecond)
	cnt, err = repA.presence.Count(ctx)
	if err != nil || cnt != 0 {
		t.Fatalf("expected count=0 after closing tab2, got %d err=%v", cnt, err)
	}
}

func TestMultiReplicaHotspotRace50Clients(t *testing.T) {
	pool, _, repA, repB := setupEnv(t)
	ctx := context.Background()

	const total = 50
	type contender struct {
		conn  *websocket.Conn
		reqID string
	}
	contenders := make([]contender, total)
	for i := 0; i < total; i++ {
		target := repA
		if i >= total/2 {
			target = repB
		}
		_, tok := createSessionHTTP(t, target)
		conn := dialReplica(t, target)
		authConn(t, conn, tok)
		contenders[i] = contender{conn: conn, reqID: fmt.Sprintf("race-%d", i)}
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	acks := 0
	rejects := 0

	for _, c := range contenders {
		wg.Add(1)
		go func(cc contender) {
			defer wg.Done()
			<-start
			writeFrame(t, cc.conn, protocol.CaptureRequest{
				Type:            protocol.TypeCapture,
				ClientReqID:     cc.reqID,
				BlockID:         77,
				ExpectedVersion: 0,
			})
			deadline := time.Now().Add(8 * time.Second)
			for time.Now().Before(deadline) {
				raw := readFrame(t, cc.conn, time.Until(deadline))
				var env struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &env); err == nil {
					if env.Type == protocol.TypeCaptureAck {
						mu.Lock()
						acks++
						mu.Unlock()
						return
					}
					if env.Type == protocol.TypeCaptureRejected {
						var rej protocol.CaptureRejectedMessage
						if err := json.Unmarshal(raw, &rej); err != nil {
							t.Errorf("decode rejection: %v", err)
						}
						if rej.Reason != protocol.ReasonLockedByOther && rej.Reason != protocol.ReasonStaleVersion {
							t.Errorf("unexpected hotspot rejection reason: %q", rej.Reason)
						}
						if rej.Current == nil {
							t.Errorf("expected current state on hotspot rejection: %+v", rej)
						}
						mu.Lock()
						rejects++
						mu.Unlock()
						return
					}
				}
			}
			t.Errorf("contender %s timed out waiting for capture response", cc.reqID)
		}(c)
	}
	close(start)
	wg.Wait()

	if acks != 1 || rejects != total-1 {
		t.Fatalf("expected 1 ack and %d rejections, got acks=%d rejects=%d", total-1, acks, rejects)
	}

	var version int64
	if err := pool.QueryRow(ctx, "SELECT version FROM blocks WHERE id = 77").Scan(&version); err != nil {
		t.Fatalf("query block 77 version: %v", err)
	}
	if version != 1 {
		t.Fatalf("expected block 77 version=1, got %d", version)
	}

	var eventCount int
	var prevOwner *string
	if err := pool.QueryRow(ctx, "SELECT COUNT(*) FROM board_events").Scan(&eventCount); err != nil {
		t.Fatalf("count board_events: %v", err)
	}
	if eventCount != 1 {
		t.Fatalf("expected strictly 1 board_events row, got %d", eventCount)
	}
	if err := pool.QueryRow(ctx, "SELECT prev_owner_id FROM board_events WHERE seq = 1").Scan(&prevOwner); err != nil {
		t.Fatalf("query prev_owner_id: %v", err)
	}
	if prevOwner != nil {
		t.Fatalf("expected prev_owner_id NULL, got %v", *prevOwner)
	}
}

func TestMultiReplicaEventsCatchupAndResync410(t *testing.T) {
	_, _, repA, repB := setupEnv(t)
	ctx := context.Background()

	_, tok := createSessionHTTP(t, repA)
	conn := dialReplica(t, repA)
	authConn(t, conn, tok)

	// Perform 3 captures sequentially (respecting 600ms cooldown).
	for i := 0; i < 3; i++ {
		if i > 0 {
			time.Sleep(650 * time.Millisecond)
		}
		writeFrame(t, conn, protocol.CaptureRequest{
			Type:            protocol.TypeCapture,
			ClientReqID:     fmt.Sprintf("ev-%d", i),
			BlockID:         100 + i,
			ExpectedVersion: 0,
		})
		_ = readUntilType(t, conn, protocol.TypeCaptureAck, 5*time.Second)
	}

	// GET /api/events?since=0 on Replica B returns strictly contiguous 1..3.
	resp, err := http.Get(repB.server.URL + "/api/events?since=0")
	if err != nil {
		t.Fatalf("GET /api/events failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var page struct {
		CurrentSeq int64                   `json:"currentSeq"`
		Events     []protocol.DeltaMessage `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		t.Fatalf("decode events page: %v", err)
	}
	if page.CurrentSeq != 3 || len(page.Events) != 3 {
		t.Fatalf("expected currentSeq=3 and 3 events, got %+v", page)
	}
	for i, ev := range page.Events {
		if ev.Seq != int64(i+1) {
			t.Fatalf("expected contiguous seq %d, got %d", i+1, ev.Seq)
		}
	}

	// since > currentSeq -> 410 resync_required.
	respFuture, err := http.Get(repB.server.URL + "/api/events?since=9999")
	if err != nil {
		t.Fatalf("GET /api/events future failed: %v", err)
	}
	_ = respFuture.Body.Close()
	if respFuture.StatusCode != http.StatusGone {
		t.Fatalf("expected 410 for since=9999, got %d", respFuture.StatusCode)
	}

	// Prune events retaining only latest 1 -> since=0 returns 410.
	if _, err := repA.repo.PruneEvents(ctx, 1); err != nil {
		t.Fatalf("PruneEvents failed: %v", err)
	}
	respPruned, err := http.Get(repB.server.URL + "/api/events?since=0")
	if err != nil {
		t.Fatalf("GET /api/events pruned failed: %v", err)
	}
	defer func() { _ = respPruned.Body.Close() }()
	if respPruned.StatusCode != http.StatusGone {
		t.Fatalf("expected 410 for pruned history, got %d", respPruned.StatusCode)
	}
}
