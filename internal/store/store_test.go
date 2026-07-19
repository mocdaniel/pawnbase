package store

import (
	"context"
	"os"
	"testing"
	"time"
)

// ptr is a tiny generic helper for the nullable pointer fields.
func ptr[T any](v T) *T { return &v }

// newTestPool opens a pool against TEST_DATABASE_URL, migrates, and registers a
// cleanup that removes every row this test wrote (keyed on its unique
// username) so the test is self-contained and can share a database. It skips
// when TEST_DATABASE_URL is unset so `go test ./...` stays green without a DB.
func newTestPool(t *testing.T, username string) *Pool {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to run store integration tests")
	}
	ctx := context.Background()
	p, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		_, _ = p.db.Exec(context.Background(), "DELETE FROM games WHERE username = $1", username)
		p.Close()
	})
	if err := p.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if err := p.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return p
}

func (p *Pool) countFor(t *testing.T, username string) int {
	t.Helper()
	var n int
	if err := p.db.QueryRow(context.Background(),
		"SELECT count(*) FROM games WHERE username = $1", username).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestMigrateIsRerunnable(t *testing.T) {
	p := newTestPool(t, "pawnbase_test_migrate")
	// newTestPool already migrated once; a second call must also succeed.
	if err := p.Migrate(context.Background()); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
}

func TestUpsertRoundTripAndCoalesce(t *testing.T) {
	const user = "pawnbase_test_roundtrip"
	p := newTestPool(t, user)
	ctx := context.Background()
	end := time.Date(2025, 12, 20, 15, 4, 5, 0, time.UTC)

	base := GameRow{
		Username:       user,
		GameURL:        "https://chess.com/game/1",
		EndTime:        end,
		TimeClass:      "blitz",
		TimeControl:    "180",
		Rated:          true,
		Color:          "white",
		Result:         "win",
		PlayerRating:   1500,
		Opponent:       "rival",
		OpponentRating: 1480,
		ECO:            ptr("B01"),
		Accuracy:       ptr(float32(92.5)),
		MoveCount:      ptr(int32(30)),
	}

	// First write: no country yet.
	if err := p.Upsert(ctx, []GameRow{base}); err != nil {
		t.Fatalf("first Upsert: %v", err)
	}
	if got := p.countFor(t, user); got != 1 {
		t.Fatalf("row count after first upsert = %d, want 1", got)
	}

	// Read back and verify a few values, including the nullable roundtrip.
	var (
		result   string
		rating   int32
		eco      *string
		accuracy *float32
		country  *string
	)
	err := p.db.QueryRow(ctx,
		`SELECT result, player_rating, eco, accuracy, opponent_country
		   FROM games WHERE username=$1 AND game_url=$2`, user, base.GameURL).
		Scan(&result, &rating, &eco, &accuracy, &country)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if result != "win" || rating != 1500 || eco == nil || *eco != "B01" || accuracy == nil || *accuracy != 92.5 {
		t.Fatalf("unexpected row: result=%q rating=%d eco=%v accuracy=%v", result, rating, eco, accuracy)
	}
	if country != nil {
		t.Fatalf("opponent_country = %v, want nil", *country)
	}

	// Second write: country now known, but accuracy/eco arrive as nil. COALESCE
	// must fill the country and PRESERVE the stored accuracy/eco.
	update := base
	update.OpponentCountry = ptr("DE")
	update.Accuracy = nil
	update.ECO = nil
	if err := p.Upsert(ctx, []GameRow{update}); err != nil {
		t.Fatalf("second Upsert: %v", err)
	}
	if got := p.countFor(t, user); got != 1 {
		t.Fatalf("row count after conflict upsert = %d, want 1 (update, not insert)", got)
	}

	err = p.db.QueryRow(ctx,
		`SELECT eco, accuracy, opponent_country
		   FROM games WHERE username=$1 AND game_url=$2`, user, base.GameURL).
		Scan(&eco, &accuracy, &country)
	if err != nil {
		t.Fatalf("read back after update: %v", err)
	}
	if country == nil || *country != "DE" {
		t.Fatalf("opponent_country = %v, want DE (late value should fill in)", country)
	}
	if accuracy == nil || *accuracy != 92.5 {
		t.Fatalf("accuracy = %v, want preserved 92.5 (nil must not wipe)", accuracy)
	}
	if eco == nil || *eco != "B01" {
		t.Fatalf("eco = %v, want preserved B01 (nil must not wipe)", eco)
	}
}

func TestUpsertEmptyIsNoop(t *testing.T) {
	p := newTestPool(t, "pawnbase_test_empty")
	if err := p.Upsert(context.Background(), nil); err != nil {
		t.Fatalf("empty Upsert: %v", err)
	}
}
