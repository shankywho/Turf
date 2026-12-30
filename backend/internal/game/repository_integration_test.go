package game

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shankywho/turf/backend/internal/db"
	"github.com/shankywho/turf/backend/internal/protocol"
)

func setupIntegrationRepo(t *testing.T) (*pgxpool.Pool, *Repository) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping Postgres integration test")
	}

	ctx := context.Background()
	pool, err := db.NewPostgresPool(ctx, dsn)
	if err != nil {
		t.Fatalf("connect test postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(ctx, pool, nil); err != nil {
		t.Fatalf("migrate test postgres: %v", err)
	}

	// Reset board state cleanly for deterministic integration assertions.
	_, err = pool.Exec(ctx, `
		TRUNCATE TABLE board_events;
		UPDATE blocks SET owner_id = NULL, version = 0, captured_at = NULL, locked_until = NULL;
		UPDATE board_meta SET current_seq = 0 WHERE id = 1;
		DELETE FROM users;
	`)
	if err != nil {
		t.Fatalf("reset test db: %v", err)
	}

	return pool, NewRepository(pool)
}

func insertTestUser(t *testing.T, pool *pgxpool.Pool, name, color string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := pool.Exec(context.Background(),
		"INSERT INTO users (id, token_hash, display_name, color_hex) VALUES ($1, $2, $3, $4)",
		id, "hash-"+id.String(), name, color,
	)
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	return id
}

func TestRepositoryConcurrentRace(t *testing.T) {
	pool, repo := setupIntegrationRepo(t)
	ctx := context.Background()

	const contenders = 50
	users := make([]uuid.UUID, contenders)
	for i := 0; i < contenders; i++ {
		users[i] = insertTestUser(t, pool, fmt.Sprintf("P%d", i), "#C94A38")
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount := 0
	rejectCount := 0

	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(uid uuid.UUID) {
			defer wg.Done()
			<-start
			res, err := repo.CaptureBlock(ctx, uid, 0, 0)
			if err != nil {
				t.Errorf("CaptureBlock error: %v", err)
				return
			}
			mu.Lock()
			if res.Status == "OK" {
				okCount++
			} else {
				rejectCount++
			}
			mu.Unlock()
		}(users[i])
	}
	close(start)
	wg.Wait()

	if okCount != 1 || rejectCount != contenders-1 {
		t.Fatalf("expected 1 OK and %d rejections, got ok=%d reject=%d", contenders-1, okCount, rejectCount)
	}

	seq, err := repo.CurrentSeq(ctx)
	if err != nil {
		t.Fatalf("CurrentSeq error: %v", err)
	}
	if seq != 1 {
		t.Fatalf("expected current_seq=1, got %d", seq)
	}
}

func TestRepositoryStealOwnClickAndPriority(t *testing.T) {
	pool, repo := setupIntegrationRepo(t)
	ctx := context.Background()

	u1 := insertTestUser(t, pool, "One", "#C94A38")
	u2 := insertTestUser(t, pool, "Two", "#2D6A7B")

	res, err := repo.CaptureBlock(ctx, u1, 5, 0)
	if err != nil || res.Status != "OK" || res.NewVersion != 1 || res.PrevOwnerID != nil {
		t.Fatalf("unexpected initial capture: res=%+v err=%v", res, err)
	}

	// Own-tile click returns ALREADY_OWNED without advancing seq/version.
	own, err := repo.CaptureBlock(ctx, u1, 5, 1)
	if err != nil || own.Status != protocol.ReasonAlreadyOwned {
		t.Fatalf("expected ALREADY_OWNED, got res=%+v err=%v", own, err)
	}

	// While locked, stale expectedVersion still reports LOCKED_BY_OTHER first.
	locked, err := repo.CaptureBlock(ctx, u2, 5, 0)
	if err != nil || locked.Status != protocol.ReasonLockedByOther || locked.RetryAfterMs <= 0 {
		t.Fatalf("expected LOCKED_BY_OTHER with positive retryAfterMs, got res=%+v err=%v", locked, err)
	}

	// Expire shield and verify STALE_VERSION then steal with true prev_owner_id.
	if _, err := pool.Exec(ctx, "UPDATE blocks SET locked_until = NOW() - interval '1 second' WHERE id = 5"); err != nil {
		t.Fatalf("expire lock: %v", err)
	}

	stale, err := repo.CaptureBlock(ctx, u2, 5, 0)
	if err != nil || stale.Status != protocol.ReasonStaleVersion {
		t.Fatalf("expected STALE_VERSION, got res=%+v err=%v", stale, err)
	}

	stolen, err := repo.CaptureBlock(ctx, u2, 5, 1)
	if err != nil || stolen.Status != "OK" {
		t.Fatalf("expected steal OK, got res=%+v err=%v", stolen, err)
	}
	if stolen.PrevOwnerID == nil || *stolen.PrevOwnerID != u1.String() {
		t.Fatalf("expected prev_owner_id=%s, got %v", u1, stolen.PrevOwnerID)
	}
}

func TestRepositorySnapshotEventsAndPrune(t *testing.T) {
	pool, repo := setupIntegrationRepo(t)
	ctx := context.Background()

	u1 := insertTestUser(t, pool, "Active", "#C94A38")
	_ = insertTestUser(t, pool, "Inactive", "#2D6A7B")

	for i := 0; i < 3; i++ {
		res, err := repo.CaptureBlock(ctx, u1, i, 0)
		if err != nil || res.Status != "OK" {
			t.Fatalf("capture %d failed: res=%+v err=%v", i, res, err)
		}
	}

	snap, err := repo.LoadSnapshot(ctx, &u1)
	if err != nil {
		t.Fatalf("LoadSnapshot error: %v", err)
	}
	if len(snap.Blocks) != protocol.TotalBlocks {
		t.Fatalf("expected 1000 blocks, got %d", len(snap.Blocks))
	}
	if len(snap.Users) != 1 || snap.Users[0].ID != u1.String() {
		t.Fatalf("expected only active owner in snapshot, got %+v", snap.Users)
	}

	page, err := repo.LoadEventsSince(ctx, 3)
	if err != nil || len(page.Events) != 0 {
		t.Fatalf("expected empty catch-up at head, got %+v err=%v", page, err)
	}

	page, err = repo.LoadEventsSince(ctx, 1)
	if err != nil || len(page.Events) != 2 || page.Events[0].Seq != 2 || page.Events[1].Seq != 3 {
		t.Fatalf("expected events [2,3], got %+v err=%v", page, err)
	}

	if _, err := repo.LoadEventsSince(ctx, 4); !errors.Is(err, ErrResyncRequired) {
		t.Fatalf("expected ErrResyncRequired for since > currentSeq, got %v", err)
	}

	deleted, err := repo.PruneEvents(ctx, 1)
	if err != nil || deleted != 2 {
		t.Fatalf("expected 2 pruned events, got %d err=%v", deleted, err)
	}

	if _, err := repo.LoadEventsSince(ctx, 0); !errors.Is(err, ErrResyncRequired) {
		t.Fatalf("expected ErrResyncRequired for pruned history, got %v", err)
	}
}
