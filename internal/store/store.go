// Package store persists chess games to Postgres: one normalized row per game
// per configured player. This results in a durable, query-friendly table that
// can be sliced with plain SQL. A GameRow is the canonical DTO produced by the
// ingest package and written here via an idempotent UPSERT.
package store

import (
	"context"
	_ "embed"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schemaSQL string

// GameRow is one game from a single configured player's point of view. Nullable
// columns are pointers so a nil value maps to SQL NULL (pgx encodes this
// natively); NULL always means "unknown", never a real zero. The struct carries
// no pgx/database-sql types so it stays a clean DTO across the package boundary.
type GameRow struct {
	Username        string
	GameURL         string
	EndTime         time.Time
	TimeClass       string
	TimeControl     string
	Rated           bool
	Color           string // white | black
	Result          string // win | loss | draw
	PlayerRating    int32
	Opponent        string
	OpponentRating  int32
	OpponentCountry *string
	ECO             *string
	Accuracy        *float32
	MoveCount       *int32
	DurationSeconds *int32
	AvgMoveSecs     *float32
}

// Pool wraps a pgx connection pool so pgx types never leak past the store
// boundary; Ping/Migrate/Upsert/Close are the whole API.
type Pool struct {
	db *pgxpool.Pool
}

// Open parses dsn and builds a connection pool. It does not connect eagerly —
// call Ping to fail fast on an unreachable database.
func Open(ctx context.Context, dsn string) (*Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("store: parse dsn: %w", err)
	}
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: open pool: %w", err)
	}
	return &Pool{db: db}, nil
}

// Ping verifies connectivity. Used at startup and by the /healthz endpoint.
func (p *Pool) Ping(ctx context.Context) error {
	if err := p.db.Ping(ctx); err != nil {
		return fmt.Errorf("store: ping: %w", err)
	}
	return nil
}

// Migrate applies the embedded schema. It is idempotent (CREATE ... IF NOT
// EXISTS) and safe to run on every startup. It takes a session-level advisory
// lock so concurrent instances migrating the same database serialize rather
// than race on the DDL.
func (p *Pool) Migrate(ctx context.Context) error {
	conn, err := p.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire for migrate: %w", err)
	}
	defer conn.Release()

	// Arbitrary constant key; scopes the lock to pawnbase migrations.
	const lockKey = 0x7061776e // "pawn"
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", lockKey); err != nil {
		return fmt.Errorf("store: advisory lock: %w", err)
	}
	defer func() { _, _ = conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", lockKey) }()

	if _, err := conn.Exec(ctx, schemaSQL); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	return nil
}

// upsertSQL inserts one game or, on a (username, game_url) conflict, updates it.
// The three fields that can arrive on a later poll — accuracy (after a game
// review), eco (after a previously-failed PGN parse), opponent_country (after
// enrichment is enabled or a lookup succeeds) — use COALESCE so a refetch that
// lacks them preserves the stored value instead of nulling it. All other fields
// take the fresh value.
const upsertSQL = `
INSERT INTO games (
    username, game_url, end_time, time_class, time_control, rated,
    color, result, player_rating, opponent, opponent_rating,
    opponent_country, eco, accuracy, move_count, duration_seconds,
    avg_move_seconds
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
ON CONFLICT (username, game_url) DO UPDATE SET
    end_time            = EXCLUDED.end_time,
    time_class          = EXCLUDED.time_class,
    time_control        = EXCLUDED.time_control,
    rated               = EXCLUDED.rated,
    color               = EXCLUDED.color,
    result              = EXCLUDED.result,
    player_rating       = EXCLUDED.player_rating,
    opponent            = EXCLUDED.opponent,
    opponent_rating     = EXCLUDED.opponent_rating,
    move_count          = EXCLUDED.move_count,
    duration_seconds    = EXCLUDED.duration_seconds,
    avg_move_seconds    = EXCLUDED.avg_move_seconds,
    opponent_country    = COALESCE(EXCLUDED.opponent_country, games.opponent_country),
    eco                 = COALESCE(EXCLUDED.eco,              games.eco),
    accuracy            = COALESCE(EXCLUDED.accuracy,         games.accuracy)
`

// Upsert writes every row in a single transaction: a pgx.Batch pipelines all
// the statements in one round-trip, and the transaction makes the batch
// all-or-nothing so a mid-batch failure never leaves a user half-written or
// disturbs rows committed by earlier polls. An empty slice is a no-op.
func (p *Pool) Upsert(ctx context.Context, rows []GameRow) error {
	if len(rows) == 0 {
		return nil
	}

	tx, err := p.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // no-op after a successful Commit

	batch := &pgx.Batch{}
	for _, r := range rows {
		batch.Queue(upsertSQL,
			r.Username, r.GameURL, r.EndTime, r.TimeClass, r.TimeControl, r.Rated,
			r.Color, r.Result, r.PlayerRating, r.Opponent, r.OpponentRating,
			r.OpponentCountry, r.ECO, r.Accuracy, r.MoveCount, r.DurationSeconds,
			r.AvgMoveSecs,
		)
	}

	br := tx.SendBatch(ctx, batch)
	for i := range rows {
		if _, err := br.Exec(); err != nil {
			_ = br.Close()
			return fmt.Errorf("store: upsert row %d (%s): %w", i, rows[i].GameURL, err)
		}
	}
	if err := br.Close(); err != nil {
		return fmt.Errorf("store: close batch: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

// Close releases the pool.
func (p *Pool) Close() { p.db.Close() }
