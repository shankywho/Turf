package game

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shankywho/turf/backend/internal/protocol"
)

// ErrResyncRequired is returned when a client's sinceSeq cannot be satisfied from board_events.
var ErrResyncRequired = errors.New("resync required")

// CaptureDBResult represents the authoritative outcome of the single-CTE capture statement.
type CaptureDBResult struct {
	Status       string
	ServerTimeMs int64

	// Populated when Status == "OK"
	Seq            int64
	PrevOwnerID    *string
	NewVersion     int64
	NewLockedUntil int64
	EventAtMs      int64
	Actor          protocol.UserDTO

	// Populated for conflict/rejection current-state payloads
	Current      *protocol.BlockStateDTO
	RetryAfterMs int64
}

// SnapshotData holds the consistent MVCC board snapshot returned to joining clients.
type SnapshotData struct {
	Seq          int64
	ServerTimeMs int64
	Self         *protocol.UserDTO
	Users        []protocol.UserDTO
	Blocks       []protocol.BlockTuple
}

// EventsPage holds ordered delta events returned by LoadEventsSince.
type EventsPage struct {
	CurrentSeq   int64
	ServerTimeMs int64
	Events       []protocol.DeltaMessage
}

type rawBlockRow struct {
	id          int
	ownerID     pgtype.UUID
	version     int64
	lockedUntil pgtype.Timestamptz
}

// Repository performs atomic PostgreSQL reads and writes for the Turf board.
type Repository struct {
	pool *pgxpool.Pool
}

// NewRepository creates a Repository backed by pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// CaptureBlock executes a single round-trip writeable-CTE SQL statement with strict lock
// ordering (blocks PK FOR UPDATE first, board_meta id=1 second only when updated yields a row).
// PostgreSQL NOW() is evaluated once per statement, keeping captured_at, locked_until, and
// server_time consistent within the atomic transaction.
func (r *Repository) CaptureBlock(ctx context.Context, actorID uuid.UUID, blockID int, expectedVersion int64) (CaptureDBResult, error) {
	const captureSQL = `
WITH prev AS (
  SELECT id, owner_id, version, locked_until
  FROM blocks
  WHERE id = $2
  FOR UPDATE
),
updated AS (
  UPDATE blocks b
  SET owner_id     = $1,
      version      = b.version + 1,
      captured_at  = NOW(),
      locked_until = NOW() + interval '5 seconds'
  FROM prev
  WHERE b.id = prev.id
    AND (b.owner_id IS NULL OR b.owner_id <> $1)
    AND (b.locked_until IS NULL OR b.locked_until <= NOW())
    AND b.version = $3
  RETURNING b.id, prev.owner_id AS prev_owner_id, b.owner_id AS new_owner_id,
            b.version, b.captured_at, b.locked_until
),
next_seq AS (
  UPDATE board_meta m
  SET current_seq = m.current_seq + 1
  FROM updated
  WHERE m.id = 1
  RETURNING m.current_seq
),
ins AS (
  INSERT INTO board_events (seq, block_id, prev_owner_id, new_owner_id, block_version, locked_until)
  SELECT n.current_seq, u.id, u.prev_owner_id, u.new_owner_id, u.version, u.locked_until
  FROM updated u
  CROSS JOIN next_seq n
  RETURNING seq, block_id, prev_owner_id, new_owner_id, block_version, locked_until, created_at
)
SELECT
  CASE
    WHEN EXISTS (SELECT 1 FROM ins)              THEN 'OK'
    WHEN NOT EXISTS (SELECT 1 FROM prev)         THEN 'NOT_FOUND'
    WHEN (SELECT owner_id FROM prev) = $1        THEN 'ALREADY_OWNED'
    WHEN (SELECT locked_until FROM prev) > NOW() THEN 'LOCKED_BY_OTHER'
    WHEN (SELECT version FROM prev) <> $3        THEN 'STALE_VERSION'
    ELSE 'CONFLICT'
  END AS status,
  NOW()                                          AS server_time,
  (SELECT seq FROM ins)                          AS seq,
  (SELECT prev_owner_id FROM ins)                AS prev_owner_id,
  (SELECT block_version FROM ins)                AS new_version,
  (SELECT locked_until FROM ins)                 AS new_locked_until,
  (SELECT created_at FROM ins)                   AS event_at,
  actor.id                                       AS actor_id,
  actor.display_name                             AS actor_name,
  actor.color_hex                                AS actor_color,
  p.owner_id                                     AS cur_owner_id,
  cu.display_name                                AS cur_owner_name,
  cu.color_hex                                   AS cur_owner_color,
  p.version                                      AS cur_version,
  p.locked_until                                 AS cur_locked_until
FROM (SELECT 1) AS _
LEFT JOIN users actor ON actor.id = $1
LEFT JOIN prev p ON TRUE
LEFT JOIN users cu ON cu.id = p.owner_id;`

	var (
		status         string
		serverTime     time.Time
		seq            pgtype.Int8
		prevOwnerID    pgtype.UUID
		newVersion     pgtype.Int8
		newLockedUntil pgtype.Timestamptz
		eventAt        pgtype.Timestamptz
		dbActorID      pgtype.UUID
		dbActorName    pgtype.Text
		dbActorColor   pgtype.Text
		curOwnerID     pgtype.UUID
		curOwnerName   pgtype.Text
		curOwnerColor  pgtype.Text
		curVersion     pgtype.Int8
		curLockedUntil pgtype.Timestamptz
	)

	err := r.pool.QueryRow(ctx, captureSQL, actorID, blockID, expectedVersion).Scan(
		&status,
		&serverTime,
		&seq,
		&prevOwnerID,
		&newVersion,
		&newLockedUntil,
		&eventAt,
		&dbActorID,
		&dbActorName,
		&dbActorColor,
		&curOwnerID,
		&curOwnerName,
		&curOwnerColor,
		&curVersion,
		&curLockedUntil,
	)
	if err != nil {
		return CaptureDBResult{}, fmt.Errorf("capture block %d: %w", blockID, err)
	}

	if !dbActorID.Valid {
		return CaptureDBResult{}, fmt.Errorf("actor user %s not found", actorID)
	}

	res := CaptureDBResult{
		Status:       status,
		ServerTimeMs: serverTime.UnixMilli(),
		Actor: protocol.UserDTO{
			ID:          uuid.UUID(dbActorID.Bytes).String(),
			DisplayName: dbActorName.String,
			Color:       dbActorColor.String,
		},
	}

	if status == "OK" {
		res.Seq = seq.Int64
		res.NewVersion = newVersion.Int64
		if newLockedUntil.Valid {
			res.NewLockedUntil = newLockedUntil.Time.UnixMilli()
		}
		if eventAt.Valid {
			res.EventAtMs = eventAt.Time.UnixMilli()
		}
		if prevOwnerID.Valid {
			prev := uuid.UUID(prevOwnerID.Bytes).String()
			res.PrevOwnerID = &prev
		}
		return res, nil
	}

	if curVersion.Valid {
		cur := &protocol.BlockStateDTO{
			Version: curVersion.Int64,
		}
		if curOwnerID.Valid {
			cur.Owner = &protocol.UserDTO{
				ID:          uuid.UUID(curOwnerID.Bytes).String(),
				DisplayName: curOwnerName.String,
				Color:       curOwnerColor.String,
			}
		}
		if curLockedUntil.Valid {
			ms := curLockedUntil.Time.UnixMilli()
			cur.LockedUntilMs = &ms
		}
		res.Current = cur
	}

	if status == protocol.ReasonLockedByOther && curLockedUntil.Valid {
		res.RetryAfterMs = computeRetryAfterMs(curLockedUntil.Time, serverTime)
	}

	return res, nil
}

// LoadSnapshot reads board_meta, all 1,000 blocks, and only active owners inside a single
// REPEATABLE READ READ ONLY transaction so the snapshot sequence and block state match.
func (r *Repository) LoadSnapshot(ctx context.Context, selfID *uuid.UUID) (SnapshotData, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return SnapshotData{}, fmt.Errorf("begin snapshot tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var currentSeq int64
	var serverTime time.Time
	if err := tx.QueryRow(ctx, "SELECT current_seq, NOW() FROM board_meta WHERE id = 1").
		Scan(&currentSeq, &serverTime); err != nil {
		return SnapshotData{}, fmt.Errorf("read board_meta: %w", err)
	}

	blockRows, err := tx.Query(ctx, "SELECT id, owner_id, version, locked_until FROM blocks ORDER BY id ASC")
	if err != nil {
		return SnapshotData{}, fmt.Errorf("query blocks: %w", err)
	}
	defer blockRows.Close()

	rawBlocks := make([]rawBlockRow, 0, protocol.TotalBlocks)
	for blockRows.Next() {
		var row rawBlockRow
		if err := blockRows.Scan(&row.id, &row.ownerID, &row.version, &row.lockedUntil); err != nil {
			return SnapshotData{}, fmt.Errorf("scan block row: %w", err)
		}
		rawBlocks = append(rawBlocks, row)
	}
	if err := blockRows.Err(); err != nil {
		return SnapshotData{}, fmt.Errorf("iterate block rows: %w", err)
	}

	userRows, err := tx.Query(ctx, `
		SELECT DISTINCT u.id, u.display_name, u.color_hex
		FROM blocks b
		JOIN users u ON u.id = b.owner_id
		ORDER BY u.id ASC`)
	if err != nil {
		return SnapshotData{}, fmt.Errorf("query active owners: %w", err)
	}
	defer userRows.Close()

	activeUsers := make([]protocol.UserDTO, 0)
	for userRows.Next() {
		var id uuid.UUID
		var name, color string
		if err := userRows.Scan(&id, &name, &color); err != nil {
			return SnapshotData{}, fmt.Errorf("scan active owner row: %w", err)
		}
		activeUsers = append(activeUsers, protocol.UserDTO{
			ID:          id.String(),
			DisplayName: name,
			Color:       color,
		})
	}
	if err := userRows.Err(); err != nil {
		return SnapshotData{}, fmt.Errorf("iterate active owner rows: %w", err)
	}

	var selfDTO *protocol.UserDTO
	if selfID != nil {
		var id uuid.UUID
		var name, color string
		err := tx.QueryRow(ctx, "SELECT id, display_name, color_hex FROM users WHERE id = $1", *selfID).
			Scan(&id, &name, &color)
		if err == nil {
			dto := protocol.UserDTO{
				ID:          id.String(),
				DisplayName: name,
				Color:       color,
			}
			selfDTO = &dto
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return SnapshotData{}, fmt.Errorf("query self user: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return SnapshotData{}, fmt.Errorf("commit snapshot tx: %w", err)
	}

	users, tuples := buildSnapshotDTO(activeUsers, rawBlocks)
	return SnapshotData{
		Seq:          currentSeq,
		ServerTimeMs: serverTime.UnixMilli(),
		Self:         selfDTO,
		Users:        users,
		Blocks:       tuples,
	}, nil
}

// LoadEventsSince returns ordered board_events strictly after sinceSeq inside a single
// REPEATABLE READ READ ONLY transaction, or ErrResyncRequired if the gap cannot be bridged.
func (r *Repository) LoadEventsSince(ctx context.Context, sinceSeq int64) (EventsPage, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return EventsPage{}, fmt.Errorf("begin events tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var currentSeq int64
	var serverTime time.Time
	if err := tx.QueryRow(ctx, "SELECT current_seq, NOW() FROM board_meta WHERE id = 1").
		Scan(&currentSeq, &serverTime); err != nil {
		return EventsPage{}, fmt.Errorf("read board_meta: %w", err)
	}

	var minSeq int64
	var count int64
	if err := tx.QueryRow(ctx, "SELECT COALESCE(MIN(seq), 0), COUNT(*) FROM board_events").
		Scan(&minSeq, &count); err != nil {
		return EventsPage{}, fmt.Errorf("read board_events bounds: %w", err)
	}

	if shouldResync(sinceSeq, currentSeq, minSeq, count, protocol.MaxCatchupEvents) {
		return EventsPage{
			CurrentSeq:   currentSeq,
			ServerTimeMs: serverTime.UnixMilli(),
		}, ErrResyncRequired
	}

	if sinceSeq == currentSeq {
		if err := tx.Commit(ctx); err != nil {
			return EventsPage{}, fmt.Errorf("commit events tx: %w", err)
		}
		return EventsPage{
			CurrentSeq:   currentSeq,
			ServerTimeMs: serverTime.UnixMilli(),
			Events:       []protocol.DeltaMessage{},
		}, nil
	}

	rows, err := tx.Query(ctx, `
		SELECT e.seq, e.block_id, e.prev_owner_id, e.new_owner_id,
		       u.display_name, u.color_hex,
		       e.block_version, e.locked_until, e.created_at
		FROM board_events e
		JOIN users u ON u.id = e.new_owner_id
		WHERE e.seq > $1
		ORDER BY e.seq ASC`, sinceSeq)
	if err != nil {
		return EventsPage{}, fmt.Errorf("query board_events: %w", err)
	}
	defer rows.Close()

	events := make([]protocol.DeltaMessage, 0)
	for rows.Next() {
		var (
			seq         int64
			blockID     int
			prevOwnerID pgtype.UUID
			newOwnerID  uuid.UUID
			name        string
			color       string
			version     int64
			lockedUntil time.Time
			createdAt   time.Time
		)
		if err := rows.Scan(&seq, &blockID, &prevOwnerID, &newOwnerID, &name, &color, &version, &lockedUntil, &createdAt); err != nil {
			return EventsPage{}, fmt.Errorf("scan board_event: %w", err)
		}
		var prevPtr *string
		if prevOwnerID.Valid {
			s := uuid.UUID(prevOwnerID.Bytes).String()
			prevPtr = &s
		}
		events = append(events, protocol.DeltaMessage{
			Type:    protocol.TypeDelta,
			Seq:     seq,
			BlockID: blockID,
			Owner: protocol.UserDTO{
				ID:          newOwnerID.String(),
				DisplayName: name,
				Color:       color,
			},
			PrevOwnerID:   prevPtr,
			Version:       version,
			LockedUntilMs: lockedUntil.UnixMilli(),
			AtMs:          createdAt.UnixMilli(),
		})
	}
	if err := rows.Err(); err != nil {
		return EventsPage{}, fmt.Errorf("iterate board_events: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return EventsPage{}, fmt.Errorf("commit events tx: %w", err)
	}

	return EventsPage{
		CurrentSeq:   currentSeq,
		ServerTimeMs: serverTime.UnixMilli(),
		Events:       events,
	}, nil
}

// CurrentSeq returns the latest board_meta.current_seq value.
func (r *Repository) CurrentSeq(ctx context.Context) (int64, error) {
	var seq int64
	if err := r.pool.QueryRow(ctx, "SELECT current_seq FROM board_meta WHERE id = 1").Scan(&seq); err != nil {
		return 0, fmt.Errorf("read current_seq: %w", err)
	}
	return seq, nil
}

// PruneEvents deletes board_events older than current_seq - retain and returns deleted row count.
func (r *Repository) PruneEvents(ctx context.Context, retain int64) (int64, error) {
	tag, err := r.pool.Exec(ctx,
		"DELETE FROM board_events WHERE seq <= (SELECT current_seq - $1 FROM board_meta WHERE id = 1)",
		retain,
	)
	if err != nil {
		return 0, fmt.Errorf("prune board_events: %w", err)
	}
	return tag.RowsAffected(), nil
}

func computeRetryAfterMs(lockedUntil, serverTime time.Time) int64 {
	diff := lockedUntil.Sub(serverTime).Milliseconds()
	if diff < 0 {
		return 0
	}
	return diff
}

func shouldResync(sinceSeq, currentSeq, minSeq, count, maxCatchup int64) bool {
	if sinceSeq < 0 || sinceSeq > currentSeq {
		return true
	}
	if currentSeq-sinceSeq > maxCatchup {
		return true
	}
	if sinceSeq < currentSeq && count == 0 {
		return true
	}
	if count > 0 && sinceSeq < minSeq-1 {
		return true
	}
	return false
}

func buildSnapshotDTO(users []protocol.UserDTO, rawBlocks []rawBlockRow) ([]protocol.UserDTO, []protocol.BlockTuple) {
	idxByID := make(map[string]int, len(users))
	for i, u := range users {
		idxByID[u.ID] = i
	}

	tuples := make([]protocol.BlockTuple, len(rawBlocks))
	for i, b := range rawBlocks {
		ownerIdx := -1
		if b.ownerID.Valid {
			idStr := uuid.UUID(b.ownerID.Bytes).String()
			if idx, ok := idxByID[idStr]; ok {
				ownerIdx = idx
			}
		}
		var lockedMs int64
		if b.lockedUntil.Valid {
			lockedMs = b.lockedUntil.Time.UnixMilli()
		}
		tuples[i] = protocol.BlockTuple{
			ID:            b.id,
			OwnerIdx:      ownerIdx,
			Version:       b.version,
			LockedUntilMs: lockedMs,
		}
	}
	return users, tuples
}
