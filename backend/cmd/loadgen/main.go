package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/shankywho/turf/backend/internal/protocol"
)

type botBlock struct {
	ownerID string
	version int64
}

type bot struct {
	id      int
	token   string
	userID  string
	conn    *websocket.Conn
	origin  string
	apiBase string

	mu            sync.Mutex
	blocks        [protocol.TotalBlocks]botBlock
	contiguousSeq int64
	seenSeqs      map[int64]struct{}
	lastKnownSeq  int64
	pendingSent   map[string]time.Time // clientReqId -> monotonic sendTime
	pendingBlock  map[string]int       // clientReqId -> blockId

	stats *collector
}

type collector struct {
	mu           sync.Mutex
	sent         atomic.Int64
	acks         atomic.Int64
	wsErrors     atomic.Int64
	rejects      map[string]int64
	ackLatencies []time.Duration
	fanoutLats   []time.Duration
	seqSendTime  map[int64]time.Time // ack.seq -> winning bot sendTime (shared monotonic clock)
}

func newCollector() *collector {
	return &collector{
		rejects:     make(map[string]int64),
		seqSendTime: make(map[int64]time.Time),
	}
}

func (c *collector) recordReject(reason string) {
	c.mu.Lock()
	c.rejects[reason]++
	c.mu.Unlock()
}

func (c *collector) recordAck(seq int64, sendTime time.Time, ackTime time.Time) {
	c.acks.Add(1)
	rtt := ackTime.Sub(sendTime)
	c.mu.Lock()
	c.ackLatencies = append(c.ackLatencies, rtt)
	c.seqSendTime[seq] = sendTime
	c.mu.Unlock()
}

func (c *collector) recordRemoteDelta(seq int64, recvTime time.Time) {
	c.mu.Lock()
	sendTime, ok := c.seqSendTime[seq]
	if ok {
		c.fanoutLats = append(c.fanoutLats, recvTime.Sub(sendTime))
	}
	c.mu.Unlock()
}

func (b *bot) applySnapshot(snap protocol.SnapshotMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.blocks {
		b.blocks[i] = botBlock{}
	}
	for _, tuple := range snap.Blocks {
		if tuple.ID < 0 || tuple.ID >= protocol.TotalBlocks {
			continue
		}
		ownerID := ""
		if tuple.OwnerIdx >= 0 && tuple.OwnerIdx < len(snap.Users) {
			ownerID = snap.Users[tuple.OwnerIdx].ID
		}
		b.blocks[tuple.ID] = botBlock{ownerID: ownerID, version: tuple.Version}
	}
	b.contiguousSeq = snap.Seq
	b.lastKnownSeq = snap.Seq
	b.seenSeqs = make(map[int64]struct{})
}

func (b *bot) applyDelta(d protocol.DeltaMessage) {
	b.mu.Lock()
	if d.BlockID >= 0 && d.BlockID < protocol.TotalBlocks {
		cur := b.blocks[d.BlockID]
		if d.Version > cur.version {
			b.blocks[d.BlockID] = botBlock{ownerID: d.Owner.ID, version: d.Version}
		}
	}
	if d.Seq > b.lastKnownSeq {
		b.lastKnownSeq = d.Seq
	}
	if d.Seq > b.contiguousSeq {
		b.seenSeqs[d.Seq] = struct{}{}
		for {
			if _, ok := b.seenSeqs[b.contiguousSeq+1]; ok {
				delete(b.seenSeqs, b.contiguousSeq+1)
				b.contiguousSeq++
				continue
			}
			break
		}
	}
	isRemote := d.Owner.ID != b.userID
	b.mu.Unlock()

	if isRemote {
		b.stats.recordRemoteDelta(d.Seq, time.Now())
	}
}

func (b *bot) applyAck(ack protocol.CaptureAckMessage) {
	recv := time.Now()
	b.mu.Lock()
	sendTime, ok := b.pendingSent[ack.ClientReqID]
	delete(b.pendingSent, ack.ClientReqID)
	delete(b.pendingBlock, ack.ClientReqID)
	if ack.BlockID >= 0 && ack.BlockID < protocol.TotalBlocks {
		if ack.Version > b.blocks[ack.BlockID].version {
			b.blocks[ack.BlockID] = botBlock{ownerID: b.userID, version: ack.Version}
		}
	}
	b.mu.Unlock()
	if ok {
		b.stats.recordAck(ack.Seq, sendTime, recv)
	}
}

func (b *bot) applyRejected(rej protocol.CaptureRejectedMessage) {
	b.mu.Lock()
	delete(b.pendingSent, rej.ClientReqID)
	delete(b.pendingBlock, rej.ClientReqID)
	if rej.Current != nil && rej.BlockID >= 0 && rej.BlockID < protocol.TotalBlocks {
		if rej.Current.Version >= b.blocks[rej.BlockID].version {
			ownerID := ""
			if rej.Current.Owner != nil {
				ownerID = rej.Current.Owner.ID
			}
			b.blocks[rej.BlockID] = botBlock{ownerID: ownerID, version: rej.Current.Version}
		}
	}
	b.mu.Unlock()
	b.stats.recordReject(rej.Reason)
}

func (b *bot) catchUpIfNeeded(ctx context.Context) error {
	b.mu.Lock()
	since := b.contiguousSeq
	target := b.lastKnownSeq
	b.mu.Unlock()
	if target <= since && len(b.seenSeqs) == 0 {
		return nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/events?since=%d", b.apiBase, since), nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bot %d catch-up HTTP %d", b.id, resp.StatusCode)
	}
	var page struct {
		CurrentSeq int64                   `json:"currentSeq"`
		Events     []protocol.DeltaMessage `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&page); err != nil {
		return err
	}
	for _, ev := range page.Events {
		b.applyDelta(ev)
	}
	return nil
}

func (b *bot) stateHash() (int64, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.contiguousSeq, hashBlocks(b.blocks[:])
}

func hashBlocks(blocks []botBlock) string {
	h := sha256.New()
	for i, blk := range blocks {
		fmt.Fprintf(h, "%d:%s:%d;", i, blk.ownerID, blk.version)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func formatMs(d time.Duration) string {
	return fmt.Sprintf("%.2fms", float64(d.Microseconds())/1000.0)
}

func createBotSession(ctx context.Context, apiBase, origin string) (protocol.UserDTO, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiBase+"/api/session", nil)
	if err != nil {
		return protocol.UserDTO{}, "", err
	}
	req.Header.Set("Origin", origin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return protocol.UserDTO{}, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests {
		return protocol.UserDTO{}, "", fmt.Errorf("HTTP 429 rate-limited creating session (start local server with RATE_LIMIT_SESSION_PER_MIN=200 for benchmarking)")
	}
	if resp.StatusCode != http.StatusCreated {
		return protocol.UserDTO{}, "", fmt.Errorf("POST /api/session returned HTTP %d", resp.StatusCode)
	}
	var body struct {
		User  protocol.UserDTO `json:"user"`
		Token string           `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return protocol.UserDTO{}, "", err
	}
	return body.User, body.Token, nil
}

func pickBlockID(mode string, rng *rand.Rand) int {
	switch mode {
	case "hotspot":
		return rng.IntN(5)
	case "spread":
		return rng.IntN(protocol.TotalBlocks)
	default: // mixed: 70% hotspot (0..4), 30% spread (0..999)
		if rng.Float64() < 0.70 {
			return rng.IntN(5)
		}
		return rng.IntN(protocol.TotalBlocks)
	}
}

func main() {
	apiURL := flag.String("api", "http://localhost:8080", "Backend HTTP base URL")
	wsURL := flag.String("ws", "ws://localhost:8080/ws", "Backend WebSocket URL")
	origin := flag.String("origin", "http://localhost:5173", "Origin header for HTTP/WS requests")
	botCount := flag.Int("bots", 50, "Number of concurrent bots")
	duration := flag.Duration("duration", 15*time.Second, "Load test duration")
	mode := flag.String("mode", "mixed", "Capture mode: hotspot | spread | mixed")
	interval := flag.Duration("interval", 700*time.Millisecond, "Per-bot capture interval (jittered)")
	drain := flag.Duration("drain", 2*time.Second, "Post-run drain duration before convergence check")
	flag.Parse()

	if *botCount <= 0 {
		fmt.Fprintln(os.Stderr, "-bots must be > 0")
		os.Exit(1)
	}
	if *mode != "hotspot" && *mode != "spread" && *mode != "mixed" {
		fmt.Fprintf(os.Stderr, "invalid -mode %q (expected hotspot, spread, or mixed)\n", *mode)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stats := newCollector()
	bots := make([]*bot, 0, *botCount)

	// 1. Create sessions and connect/auth all bots.
	for i := 0; i < *botCount; i++ {
		user, token, err := createBotSession(ctx, *apiURL, *origin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to create session for bot %d: %v\n", i, err)
			os.Exit(1)
		}
		conn, _, err := websocket.Dial(ctx, *wsURL, &websocket.DialOptions{
			HTTPHeader: http.Header{"Origin": []string{*origin}},
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "failed to connect bot %d: %v\n", i, err)
			os.Exit(1)
		}
		conn.SetReadLimit(1 << 20)

		b := &bot{
			id:           i,
			token:        token,
			userID:       user.ID,
			conn:         conn,
			origin:       *origin,
			apiBase:      *apiURL,
			seenSeqs:     make(map[int64]struct{}),
			pendingSent:  make(map[string]time.Time),
			pendingBlock: make(map[string]int),
			stats:        stats,
		}

		// Wait for snapshot.
		_, snapRaw, err := conn.Read(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bot %d failed reading snapshot: %v\n", i, err)
			os.Exit(1)
		}
		var snap protocol.SnapshotMessage
		if err := json.Unmarshal(snapRaw, &snap); err != nil || snap.Type != protocol.TypeSnapshot {
			fmt.Fprintf(os.Stderr, "bot %d expected snapshot, got: %s\n", i, string(snapRaw))
			os.Exit(1)
		}
		b.applySnapshot(snap)

		// Authenticate via first frame.
		authBytes, _ := json.Marshal(protocol.AuthRequest{Type: protocol.TypeAuth, Token: token})
		if err := conn.Write(ctx, websocket.MessageText, authBytes); err != nil {
			fmt.Fprintf(os.Stderr, "bot %d failed sending auth: %v\n", i, err)
			os.Exit(1)
		}
		authed := false
		for !authed {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				fmt.Fprintf(os.Stderr, "bot %d failed reading auth response: %v\n", i, err)
				os.Exit(1)
			}
			var env protocol.ClientEnvelope
			_ = json.Unmarshal(raw, &env)
			switch env.Type {
			case protocol.TypeAuthOK:
				authed = true
			case protocol.TypeAuthError:
				fmt.Fprintf(os.Stderr, "bot %d auth error: %s\n", i, string(raw))
				os.Exit(1)
			case protocol.TypeDelta:
				var d protocol.DeltaMessage
				if json.Unmarshal(raw, &d) == nil {
					b.applyDelta(d)
				}
			}
		}

		bots = append(bots, b)
	}

	// Start reader goroutines.
	var readerWG sync.WaitGroup
	readCtx, cancelReaders := context.WithCancel(context.Background())
	for _, b := range bots {
		readerWG.Add(1)
		go func(bb *bot) {
			defer readerWG.Done()
			for {
				_, raw, err := bb.conn.Read(readCtx)
				if err != nil {
					if readCtx.Err() == nil {
						stats.wsErrors.Add(1)
						fmt.Fprintf(os.Stderr, "bot %d read error: %v\n", bb.id, err)
					}
					return
				}
				var env struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &env); err != nil {
					continue
				}
				switch env.Type {
				case protocol.TypeDelta:
					var d protocol.DeltaMessage
					if json.Unmarshal(raw, &d) == nil {
						bb.applyDelta(d)
					}
				case protocol.TypeCaptureAck:
					var ack protocol.CaptureAckMessage
					if json.Unmarshal(raw, &ack) == nil {
						bb.applyAck(ack)
					}
				case protocol.TypeCaptureRejected:
					var rej protocol.CaptureRejectedMessage
					if json.Unmarshal(raw, &rej) == nil {
						bb.applyRejected(rej)
					}
				case protocol.TypeResyncCheck:
					var rc protocol.ResyncCheckMessage
					if json.Unmarshal(raw, &rc) == nil {
						bb.mu.Lock()
						if rc.CurrentSeq > bb.lastKnownSeq {
							bb.lastKnownSeq = rc.CurrentSeq
						}
						bb.mu.Unlock()
					}
				}
			}
		}(b)
	}

	// 2. Run capture loop for -duration.
	fmt.Printf("Connected %d bots (mode=%s, duration=%s, interval=%s). Running...\n", len(bots), *mode, *duration, *interval)
	runCtx, cancelRun := context.WithTimeout(ctx, *duration)
	var senderWG sync.WaitGroup
	for i, b := range bots {
		senderWG.Add(1)
		go func(idx int, bb *bot) {
			defer senderWG.Done()
			rng := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(idx+1)))
			// Stagger startup jitter so all bots don't fire on the exact same tick.
			initDelay := time.Duration(rng.Int64N(int64(*interval)))
			select {
			case <-time.After(initDelay):
			case <-runCtx.Done():
				return
			}
			reqSeq := 0
			for runCtx.Err() == nil {
				blockID := pickBlockID(*mode, rng)
				reqSeq++
				reqID := fmt.Sprintf("b%d-r%d", bb.id, reqSeq)

				bb.mu.Lock()
				expectedVer := bb.blocks[blockID].version
				sendTime := time.Now()
				bb.pendingSent[reqID] = sendTime
				bb.pendingBlock[reqID] = blockID
				bb.mu.Unlock()

				payload, _ := json.Marshal(protocol.CaptureRequest{
					Type:            protocol.TypeCapture,
					ClientReqID:     reqID,
					BlockID:         blockID,
					ExpectedVersion: expectedVer,
				})
				stats.sent.Add(1)
				wCtx, wCancel := context.WithTimeout(ctx, 2*time.Second)
				err := bb.conn.Write(wCtx, websocket.MessageText, payload)
				wCancel()
				if err != nil {
					if runCtx.Err() == nil {
						stats.wsErrors.Add(1)
						fmt.Fprintf(os.Stderr, "bot %d write error: %v\n", bb.id, err)
					}
					return
				}

				jitter := time.Duration(rng.Int64N(int64(*interval/5) + 1))
				select {
				case <-time.After(*interval + jitter):
				case <-runCtx.Done():
					return
				}
			}
		}(i, b)
	}
	senderWG.Wait()
	cancelRun()

	// 3. Drain post-run deltas and run catch-up if any bot observed a gap.
	time.Sleep(*drain)
	for _, b := range bots {
		_ = b.catchUpIfNeeded(context.Background())
	}

	cancelReaders()
	for _, b := range bots {
		_ = b.conn.Close(websocket.StatusNormalClosure, "done")
	}
	readerWG.Wait()

	// 4. Report statistics.
	stats.mu.Lock()
	ackLats := append([]time.Duration(nil), stats.ackLatencies...)
	fanoutLats := append([]time.Duration(nil), stats.fanoutLats...)
	rejects := make(map[string]int64, len(stats.rejects))
	for k, v := range stats.rejects {
		rejects[k] = v
	}
	stats.mu.Unlock()

	sort.Slice(ackLats, func(i, j int) bool { return ackLats[i] < ackLats[j] })
	sort.Slice(fanoutLats, func(i, j int) bool { return fanoutLats[i] < fanoutLats[j] })

	acks := stats.acks.Load()
	sent := stats.sent.Load()
	wsErrs := stats.wsErrors.Load()
	acksPerSec := float64(acks) / duration.Seconds()

	fmt.Println("\n=== Load Generator Summary ===")
	fmt.Printf("Bots: %d | Mode: %s | Duration: %s\n", len(bots), *mode, *duration)
	fmt.Printf("Captures sent: %d | ACKs: %d (%.2f ack/s) | WS errors: %d\n", sent, acks, acksPerSec, wsErrs)
	fmt.Printf("Rejections by reason:\n")
	if len(rejects) == 0 {
		fmt.Println("  (none)")
	} else {
		reasons := make([]string, 0, len(rejects))
		for r := range rejects {
			reasons = append(reasons, r)
		}
		sort.Strings(reasons)
		for _, r := range reasons {
			fmt.Printf("  %-18s %d\n", r+":", rejects[r])
		}
	}
	fmt.Printf("ACK RTT (n=%d):        p50=%s  p95=%s  p99=%s  max=%s\n",
		len(ackLats),
		formatMs(percentile(ackLats, 0.50)),
		formatMs(percentile(ackLats, 0.95)),
		formatMs(percentile(ackLats, 0.99)),
		formatMs(percentile(ackLats, 1.00)),
	)
	fmt.Printf("Remote fan-out (n=%d, shared monotonic clock: send -> commit -> Pub/Sub -> WS write):\n", len(fanoutLats))
	fmt.Printf("                       p50=%s  p95=%s  p99=%s  max=%s\n",
		formatMs(percentile(fanoutLats, 0.50)),
		formatMs(percentile(fanoutLats, 0.95)),
		formatMs(percentile(fanoutLats, 0.99)),
		formatMs(percentile(fanoutLats, 1.00)),
	)

	// 5. Post-run convergence invariant check.
	refSeq, refHash := bots[0].stateHash()
	converged := true
	for _, b := range bots[1:] {
		seq, hash := b.stateHash()
		if seq != refSeq || hash != refHash {
			fmt.Printf("CONVERGENCE MISMATCH: bot 0 (seq=%d hash=%s) != bot %d (seq=%d hash=%s)\n",
				refSeq, refHash[:12], b.id, seq, hash[:12])
			converged = false
		}
	}

	if converged && wsErrs == 0 {
		fmt.Printf("Convergence: PASS (all %d bots match at seq=%d, hash=%s)\n", len(bots), refSeq, refHash[:12])
		return
	}
	fmt.Printf("Convergence: FAIL (converged=%v, wsErrors=%d)\n", converged, wsErrs)
	os.Exit(1)
}
