package session

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shankywho/turf/backend/internal/game"
)

// ErrNotFound is returned when a session token or user ID does not exist.
var ErrNotFound = errors.New("user not found")

// User represents a Turf player record. Only token hashes are stored in Postgres.
type User struct {
	ID          uuid.UUID `json:"id"`
	DisplayName string    `json:"displayName"`
	ColorHex    string    `json:"color"`
	CreatedAt   time.Time `json:"-"`
	LastSeenAt  time.Time `json:"-"`
}

// Store persists users and anonymous bearer sessions in Postgres.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a new session Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// CreateAnonymous allocates a matte color based on active board owners, generates a
// default display name and opaque bearer token, stores only SHA-256(token) in Postgres,
// and returns the created User plus the raw token (shown once to the client).
func (s *Store) CreateAnonymous(ctx context.Context) (User, string, error) {
	usage, err := s.activeColorUsage(ctx)
	if err != nil {
		return User{}, "", err
	}

	id := uuid.New()
	color := game.PickColor(usage, rand.Int64())
	displayName := game.DefaultDisplayName(id)

	rawToken, tokenHash, err := GenerateToken()
	if err != nil {
		return User{}, "", err
	}

	const insertSQL = `
		INSERT INTO users (id, token_hash, display_name, color_hex)
		VALUES ($1, $2, $3, $4)
		RETURNING id, display_name, color_hex, created_at, last_seen_at`

	var u User
	err = s.pool.QueryRow(ctx, insertSQL, id, tokenHash, displayName, color).
		Scan(&u.ID, &u.DisplayName, &u.ColorHex, &u.CreatedAt, &u.LastSeenAt)
	if err != nil {
		return User{}, "", fmt.Errorf("insert anonymous user: %w", err)
	}

	return u, rawToken, nil
}

// GetByToken hashes rawToken and looks up the corresponding user.
func (s *Store) GetByToken(ctx context.Context, rawToken string) (User, error) {
	if rawToken == "" {
		return User{}, ErrNotFound
	}
	tokenHash := HashToken(rawToken)

	const selectSQL = `
		SELECT id, display_name, color_hex, created_at, last_seen_at
		FROM users
		WHERE token_hash = $1`

	var u User
	err := s.pool.QueryRow(ctx, selectSQL, tokenHash).
		Scan(&u.ID, &u.DisplayName, &u.ColorHex, &u.CreatedAt, &u.LastSeenAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, ErrNotFound
		}
		return User{}, fmt.Errorf("lookup user by token: %w", err)
	}

	return u, nil
}

// UpdateDisplayName updates the user's display name and last_seen_at timestamp.
// Callers must pass a pre-sanitized display name.
func (s *Store) UpdateDisplayName(ctx context.Context, userID uuid.UUID, sanitizedName string) (User, error) {
	const updateSQL = `
		UPDATE users
		SET display_name = $2, last_seen_at = NOW()
		WHERE id = $1
		RETURNING id, display_name, color_hex, created_at, last_seen_at`

	var u User
	err := s.pool.QueryRow(ctx, updateSQL, userID, sanitizedName).
		Scan(&u.ID, &u.DisplayName, &u.ColorHex, &u.CreatedAt, &u.LastSeenAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, ErrNotFound
		}
		return User{}, fmt.Errorf("update display name: %w", err)
	}

	return u, nil
}

func (s *Store) activeColorUsage(ctx context.Context) (map[string]int, error) {
	const usageSQL = `
		SELECT u.color_hex, COUNT(DISTINCT u.id)
		FROM blocks b
		JOIN users u ON u.id = b.owner_id
		GROUP BY u.color_hex`

	rows, err := s.pool.Query(ctx, usageSQL)
	if err != nil {
		return nil, fmt.Errorf("query active color usage: %w", err)
	}
	defer rows.Close()

	usage := make(map[string]int)
	for rows.Next() {
		var color string
		var count int
		if err := rows.Scan(&color, &count); err != nil {
			return nil, fmt.Errorf("scan color usage row: %w", err)
		}
		usage[color] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate color usage rows: %w", err)
	}
	return usage, nil
}
