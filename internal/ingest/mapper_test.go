package ingest

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/mocdaniel/pawnbase/internal/chesscom"
	"github.com/mocdaniel/pawnbase/internal/pgn"
)

// liveGame is a fully-specified live game the configured player "erik" won as
// White, used for deterministic field-mapping assertions.
func liveGame() chesscom.Game {
	return chesscom.Game{
		URL:         "https://chess.com/game/42",
		TimeClass:   "bullet",
		TimeControl: "60",
		Rated:       true,
		EndTime:     time.Date(2025, 12, 10, 15, 4, 5, 0, time.UTC).Unix(),
		White:       chesscom.Player{Username: "Erik", Result: "win", Rating: 1712},
		Black:       chesscom.Player{Username: "rival", Result: "resigned", Rating: 1650},
		Accuracies:  &chesscom.Accuracies{White: 91.2, Black: 84.0},
	}
}

func TestGameToRowFields(t *testing.T) {
	parsed := pgn.Game{
		FullMoves: 30,
		ECO:       "C46",
		Duration:  90 * time.Second,
		MoveTimes: []time.Duration{10 * time.Second, 8 * time.Second, 6 * time.Second, 4 * time.Second},
	}
	row, ok := gameToRow("erik", liveGame(), parsed, "DE")
	if !ok {
		t.Fatal("ok = false, want true")
	}
	if row.Username != "erik" {
		t.Errorf("Username = %q, want erik (lower-cased)", row.Username)
	}
	if row.Color != "white" || row.Result != "win" {
		t.Errorf("color/result = %q/%q, want white/win", row.Color, row.Result)
	}
	if row.PlayerRating != 1712 || row.OpponentRating != 1650 || row.Opponent != "rival" {
		t.Errorf("ratings/opponent = %d/%d/%q", row.PlayerRating, row.OpponentRating, row.Opponent)
	}
	if !row.EndTime.Equal(time.Unix(liveGame().EndTime, 0).UTC()) {
		t.Errorf("EndTime = %v", row.EndTime)
	}
	if row.Accuracy == nil || *row.Accuracy != 91.2 {
		t.Errorf("Accuracy = %v, want White's 91.2", row.Accuracy)
	}
	if row.OpponentCountry == nil || *row.OpponentCountry != "DE" {
		t.Errorf("OpponentCountry = %v, want DE", row.OpponentCountry)
	}
	if row.ECO == nil || *row.ECO != "C46" {
		t.Errorf("ECO = %v, want C46", row.ECO)
	}
	if row.MoveCount == nil || *row.MoveCount != 30 {
		t.Errorf("MoveCount = %v, want 30", row.MoveCount)
	}
	if row.DurationSeconds == nil || *row.DurationSeconds != 90 {
		t.Errorf("DurationSeconds = %v, want 90", row.DurationSeconds)
	}
	// White's plies are indices 0,2 = 10s,6s → average 8s.
	if row.AvgMoveSecs == nil || *row.AvgMoveSecs != 8 {
		t.Errorf("AvgMoveSecs = %v, want 8 (average of white plies)", row.AvgMoveSecs)
	}
}

func TestGameToRowBlackPerspective(t *testing.T) {
	parsed := pgn.Game{MoveTimes: []time.Duration{10 * time.Second, 8 * time.Second, 6 * time.Second, 4 * time.Second}}
	g := liveGame()
	g.White = chesscom.Player{Username: "rival", Result: "checkmated", Rating: 1650}
	g.Black = chesscom.Player{Username: "erik", Result: "win", Rating: 1712}
	row, ok := gameToRow("erik", g, parsed, "")
	if !ok {
		t.Fatal("ok = false")
	}
	if row.Color != "black" || row.Result != "win" {
		t.Errorf("color/result = %q/%q, want black/win", row.Color, row.Result)
	}
	if row.Accuracy == nil || *row.Accuracy != 84.0 {
		t.Errorf("Accuracy = %v, want Black's 84.0", row.Accuracy)
	}
	// Black's plies are indices 1,3 = 8s,4s → average 6s.
	if row.AvgMoveSecs == nil || *row.AvgMoveSecs != 6 {
		t.Errorf("AvgMoveSecs = %v, want 6", row.AvgMoveSecs)
	}
}

func TestGameToRowNullables(t *testing.T) {
	g := liveGame()
	g.Accuracies = nil
	// Zero-value parsed (as after a PGN parse failure): all PGN-derived NULL.
	row, ok := gameToRow("erik", g, pgn.Game{}, "")
	if !ok {
		t.Fatal("ok = false")
	}
	if row.Accuracy != nil {
		t.Errorf("Accuracy = %v, want nil", row.Accuracy)
	}
	for name, p := range map[string]any{"ECO": row.ECO, "MoveCount": row.MoveCount, "Duration": row.DurationSeconds, "Average": row.AvgMoveSecs} {
		switch v := p.(type) {
		case *string:
			if v != nil {
				t.Errorf("%s = %v, want nil", name, *v)
			}
		case *int32:
			if v != nil {
				t.Errorf("%s = %v, want nil", name, *v)
			}
		case *float32:
			if v != nil {
				t.Errorf("%s = %v, want nil", name, *v)
			}
		}
	}
}

func TestGameToRowSkips(t *testing.T) {
	daily := liveGame()
	daily.TimeClass = "daily"
	noEnd := liveGame()
	noEnd.EndTime = 0
	unmatched := liveGame()
	unmatched.White = chesscom.Player{Username: "a"}
	unmatched.Black = chesscom.Player{Username: "b"}

	for name, g := range map[string]chesscom.Game{"daily": daily, "no-end-time": noEnd, "unmatched": unmatched} {
		if _, ok := gameToRow("erik", g, pgn.Game{}, ""); ok {
			t.Errorf("%s: ok = true, want false (should be skipped)", name)
		}
	}
}

// TestGameToRowFixture drives the real December archive through the mapper and
// checks the aggregate shape against known fixture facts: 35 live games, of
// which 9 carry accuracy.
func TestGameToRowFixture(t *testing.T) {
	var env struct {
		Games []chesscom.Game `json:"games"`
	}
	if err := json.Unmarshal(readFixture(t, "games_2025_12.json"), &env); err != nil {
		t.Fatalf("unmarshal fixture: %v", err)
	}

	// Independently count live games and live-with-accuracy for a self-check.
	wantLive, wantAcc := 0, 0
	for _, g := range env.Games {
		if g.IsLive() && g.EndTime > 0 {
			wantLive++
			if g.Accuracies != nil {
				wantAcc++
			}
		}
	}

	ok, acc := 0, 0
	for _, g := range env.Games {
		row, isOK := gameToRow("erik", g, pgn.Game{}, "")
		if !isOK {
			continue
		}
		ok++
		if row.Accuracy != nil {
			acc++
		}
	}
	if ok != 35 || ok != wantLive {
		t.Errorf("live rows = %d, want 35 (independent count %d)", ok, wantLive)
	}
	if acc != 9 || acc != wantAcc {
		t.Errorf("rows with accuracy = %d, want 9 (independent count %d)", acc, wantAcc)
	}
}

func TestMean(t *testing.T) {
	s := func(secs ...int) []time.Duration {
		out := make([]time.Duration, len(secs))
		for i, n := range secs {
			out[i] = time.Duration(n) * time.Second
		}
		return out
	}
	tests := []struct {
		name  string
		in    []time.Duration
		want  float64
		wantK bool
	}{
		{"empty", nil, 0, false},
		{"single", s(2), 2, true},
		{"whole", s(2, 4, 6), 4, true},
		{"fractional", s(1, 2, 3, 4), 2.5, true},
		// A skewed set: the mean (4) differs from the median (2).
		{"skewed", s(1, 2, 9), 4, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := mean(tt.in)
			if ok != tt.wantK || (ok && got != tt.want) {
				t.Errorf("mean(%v) = %v,%v; want %v,%v", tt.in, got, ok, tt.want, tt.wantK)
			}
		})
	}

	// mean must not mutate its input.
	in := s(3, 1, 2)
	_, _ = mean(in)
	if in[0] != 3*time.Second || in[1] != 1*time.Second || in[2] != 2*time.Second {
		t.Errorf("mean mutated input: %v", in)
	}
}
