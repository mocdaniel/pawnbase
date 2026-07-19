package ingest

import (
	"strings"
	"time"

	"github.com/mocdaniel/pawnbase/internal/chesscom"
	"github.com/mocdaniel/pawnbase/internal/pgn"
	"github.com/mocdaniel/pawnbase/internal/store"
)

// gameToRow projects a single archive game into one store.GameRow from the
// configured player's point of view. It is pure (no I/O, no logging) so it can
// be table-tested directly against fixtures. ok is false — the game is skipped —
// when it is not a live game, carries no usable end time, or neither side is the
// configured player.
//
// parsed carries the PGN-derived values; on a PGN parse failure the caller
// passes the zero value, and the PGN-derived columns (eco, move_count,
// duration, average move time) fall out as NULL while result/ratings/accuracy
// still survive. opponentCountry is "" when enrichment is off or unknown.
func gameToRow(username string, g chesscom.Game, parsed pgn.Game, opponentCountry string) (store.GameRow, bool) {
	if !g.IsLive() || g.EndTime <= 0 {
		return store.GameRow{}, false
	}
	white := strings.EqualFold(g.White.Username, username)
	black := strings.EqualFold(g.Black.Username, username)
	if !white && !black {
		return store.GameRow{}, false
	}

	me, opp, color := g.Black, g.White, "black"
	if white {
		me, opp, color = g.White, g.Black, "white"
	}

	row := store.GameRow{
		Username:       strings.ToLower(username),
		GameURL:        g.URL,
		EndTime:        time.Unix(g.EndTime, 0).UTC(),
		TimeClass:      g.TimeClass,
		TimeControl:    g.TimeControl,
		Rated:          g.Rated,
		Color:          color,
		Result:         classifyResult(me.Result),
		PlayerRating:   int32(me.Rating),
		Opponent:       opp.Username,
		OpponentRating: int32(opp.Rating),
	}

	if opponentCountry != "" {
		c := opponentCountry
		row.OpponentCountry = &c
	}
	if g.Accuracies != nil {
		acc := g.Accuracies.Black
		if white {
			acc = g.Accuracies.White
		}
		a := float32(acc)
		row.Accuracy = &a
	}
	if parsed.ECO != "" {
		eco := parsed.ECO
		row.ECO = &eco
	}
	if parsed.FullMoves > 0 {
		mc := int32(parsed.FullMoves)
		row.MoveCount = &mc
	}
	if parsed.Duration > 0 {
		d := int32(parsed.Duration.Seconds())
		row.DurationSeconds = &d
	}

	// The configured player's own plies: White = even indices, Black = odd.
	start := 1
	if white {
		start = 0
	}
	var plies []time.Duration
	for i := start; i < len(parsed.MoveTimes); i += 2 {
		plies = append(plies, parsed.MoveTimes[i])
	}
	if secs, ok := mean(plies); ok {
		m := float32(secs)
		row.AvgMoveSecs = &m
	}

	return row, true
}

// mean returns the arithmetic mean of times in seconds (a fractional value —
// hence a float column). ok is false for empty input. The input is not mutated.
func mean(times []time.Duration) (secs float64, ok bool) {
	if len(times) == 0 {
		return 0, false
	}
	var total time.Duration
	for _, t := range times {
		total += t
	}
	return total.Seconds() / float64(len(times)), true
}

// drawResults is the set of raw chess.com per-player results that mean a draw.
var drawResults = map[string]bool{
	"agreed":             true,
	"repetition":         true,
	"stalemate":          true,
	"insufficient":       true,
	"50move":             true,
	"timevsinsufficient": true,
}

// classifyResult maps a raw chess.com per-player result to win/loss/draw. Only
// the literal "win" is a win; the enumerated set above are draws; everything
// else (resigned, checkmated, timeout, abandoned, ...) is a loss.
func classifyResult(r string) string {
	switch {
	case r == "win":
		return "win"
	case drawResults[r]:
		return "draw"
	default:
		return "loss"
	}
}
