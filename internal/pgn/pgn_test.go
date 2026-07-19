package pgn

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// readFixture loads a PGN from internal/pgn/testdata/.
func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return string(b)
}

func TestParseClock(t *testing.T) {
	tests := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"0:00:00", 0, false},
		{"0:30:00", 30 * time.Minute, false},
		{"0:01:00.6", 60*time.Second + 600*time.Millisecond, false},
		{"0:00:58", 58 * time.Second, false},
		{"2:00:13.3", 2*time.Hour + 13*time.Second + 300*time.Millisecond, false},
		{"", 0, true},
		{"nope", 0, true},
		{"1:2", 0, true},
	}
	for _, tt := range tests {
		got, err := parseClock(tt.in)
		if tt.wantErr {
			if err == nil {
				t.Errorf("parseClock(%q): want error, got %v", tt.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseClock(%q): unexpected error %v", tt.in, err)
			continue
		}
		if got != tt.want {
			t.Errorf("parseClock(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestParseTimeControl(t *testing.T) {
	tests := []struct {
		in       string
		wantBase time.Duration
		wantInc  time.Duration
	}{
		{"1800", 30 * time.Minute, 0},
		{"60+1", 60 * time.Second, 1 * time.Second},
		{"180+2", 180 * time.Second, 2 * time.Second},
		{"1/259200", 0, 0}, // daily: out of scope, must not panic
		{"", 0, 0},
	}
	for _, tt := range tests {
		base, inc := parseTimeControl(tt.in)
		if base != tt.wantBase || inc != tt.wantInc {
			t.Errorf("parseTimeControl(%q) = (%v, %v), want (%v, %v)",
				tt.in, base, inc, tt.wantBase, tt.wantInc)
		}
	}
}

func TestSplitPGN(t *testing.T) {
	headers, movetext, err := splitPGN(readFixture(t, "bullet_60p1.pgn"))
	if err != nil {
		t.Fatalf("splitPGN: %v", err)
	}
	if headers["TimeControl"] != "60+1" {
		t.Errorf("TimeControl = %q, want %q", headers["TimeControl"], "60+1")
	}
	if headers["White"] != "erik" {
		t.Errorf("White = %q, want %q", headers["White"], "erik")
	}
	if len(movetext) < 5 || movetext[:5] != "1. e4" {
		t.Errorf("movetext should start with %q, got %q", "1. e4", movetext[:min(20, len(movetext))])
	}
}

func TestCountMoves(t *testing.T) {
	tests := []struct {
		name      string
		movetext  string
		wantFull  int
		wantPlies int
	}{
		{"handcrafted", "1. e4 {[%clk 0:00:59.5]} 1... e5 {[%clk 0:00:58]} 2. Nf3 {[%clk 0:00:59.9]} 1-0", 2, 3},
		{"no comments even", "1. e4 e5 2. Nf3 Nc6 1/2-1/2", 2, 4},
		{"white last odd", "1. e4 e5 2. Nf3 1-0", 2, 3},
		{"single ply", "1. e4 *", 1, 1},
	}
	for _, tt := range tests {
		full, plies := countMoves(tt.movetext)
		if full != tt.wantFull || plies != tt.wantPlies {
			t.Errorf("%s: countMoves = (full=%d, plies=%d), want (full=%d, plies=%d)",
				tt.name, full, plies, tt.wantFull, tt.wantPlies)
		}
	}
}

func TestMoveTimes(t *testing.T) {
	// base=60s, inc=1s. Clocks in ply order: W1, B1, W2.
	clocks := []time.Duration{
		59500 * time.Millisecond, // W1 remaining
		58000 * time.Millisecond, // B1 remaining
		59900 * time.Millisecond, // W2 remaining
	}
	got := moveTimes(clocks, 60*time.Second, 1*time.Second)
	want := []time.Duration{
		1500 * time.Millisecond, // W1: 60 - 59.5 + 1
		3000 * time.Millisecond, // B1: 60 - 58   + 1
		600 * time.Millisecond,  // W2: 59.5 - 59.9 + 1
	}
	if len(got) != len(want) {
		t.Fatalf("moveTimes len = %d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("moveTimes[%d] = %v, want %v", i, got[i], want[i])
		}
	}

	// Empty clocks must not panic and must return empty.
	if got := moveTimes(nil, 60*time.Second, 0); len(got) != 0 {
		t.Errorf("moveTimes(nil) = %v, want empty", got)
	}
}

func TestParse(t *testing.T) {
	t.Run("handcrafted exact", func(t *testing.T) {
		g, err := Parse(readFixture(t, "handcrafted.pgn"))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if g.FullMoves != 2 || g.Plies != 3 {
			t.Errorf("moves = (full=%d, plies=%d), want (2, 3)", g.FullMoves, g.Plies)
		}
		if g.Duration != 5*time.Second {
			t.Errorf("Duration = %v, want 5s", g.Duration)
		}
		want := []time.Duration{1500 * time.Millisecond, 3000 * time.Millisecond, 600 * time.Millisecond}
		if len(g.MoveTimes) != len(want) {
			t.Fatalf("MoveTimes = %v, want %v", g.MoveTimes, want)
		}
		for i := range want {
			if g.MoveTimes[i] != want[i] {
				t.Errorf("MoveTimes[%d] = %v, want %v", i, g.MoveTimes[i], want[i])
			}
		}
	})

	t.Run("bullet fixture", func(t *testing.T) {
		g, err := Parse(readFixture(t, "bullet_60p1.pgn"))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if g.FullMoves != 7 || g.Plies != 13 {
			t.Errorf("moves = (full=%d, plies=%d), want (7, 13)", g.FullMoves, g.Plies)
		}
		if g.ECO != "C46" {
			t.Errorf("ECO = %q, want %q", g.ECO, "C46")
		}
		if g.Duration != 24*time.Second {
			t.Errorf("Duration = %v, want 24s", g.Duration)
		}
		if len(g.MoveTimes) != g.Plies {
			t.Errorf("len(MoveTimes) = %d, want %d", len(g.MoveTimes), g.Plies)
		}
	})

	t.Run("rapid fixture", func(t *testing.T) {
		g, err := Parse(readFixture(t, "rapid_1800.pgn"))
		if err != nil {
			t.Fatalf("Parse: %v", err)
		}
		if g.FullMoves != 5 || g.Plies != 10 {
			t.Errorf("moves = (full=%d, plies=%d), want (5, 10)", g.FullMoves, g.Plies)
		}
		if g.ECO != "B07" {
			t.Errorf("ECO = %q, want %q", g.ECO, "B07")
		}
		if g.Duration != 4*time.Minute {
			t.Errorf("Duration = %v, want 4m", g.Duration)
		}
		if len(g.MoveTimes) != g.Plies {
			t.Errorf("len(MoveTimes) = %d, want %d", len(g.MoveTimes), g.Plies)
		}
	})

	t.Run("garbage input errors", func(t *testing.T) {
		if _, err := Parse(""); err == nil {
			t.Error("Parse(\"\"): want error, got nil")
		}
		if _, err := Parse("not a pgn at all"); err == nil {
			t.Error("Parse(garbage): want error, got nil")
		}
	})
}
