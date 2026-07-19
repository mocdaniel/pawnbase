// Package pgn extracts the numbers the exporter needs from a chess.com game PGN:
// move count, per-move thinking time (from the {[%clk ...]} annotations), and total
// game duration (from the PGN date/time headers).
//
// Scope: only live games (bullet/blitz/rapid) are in scope for the exporter, and their
// PGNs always carry [%clk] tags, so there is no "has clocks" flag. The helpers still
// degrade safely on unexpected input (empty MoveTimes rather than a panic).
package pgn

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Game is everything the exporter derives from a single game's PGN.
type Game struct {
	FullMoves int             // highest move number reached (White-only final move still counts)
	Plies     int             // half-moves actually played
	ECO       string          // ECO opening code from the [ECO] header (e.g. "B07"); "" if absent
	Duration  time.Duration   // end - start from the PGN headers; 0 if the headers are missing
	MoveTimes []time.Duration // thinking time per ply; index 0 = White's 1st move
}

var (
	headerRE  = regexp.MustCompile(`^\[(\w+)\s+"(.*)"\]$`)
	commentRE = regexp.MustCompile(`\{[^}]*\}`)
	clkRE     = regexp.MustCompile(`\[%clk\s+([0-9:.]+)\]`)
	moveNumRE = regexp.MustCompile(`^(\d+)\.(\.\.)?$`)
)

// Parse turns a full PGN string into a Game. It returns an error for input that
// contains no moves (empty or non-PGN text).
func Parse(pgnStr string) (Game, error) {
	headers, movetext, err := splitPGN(pgnStr)
	if err != nil {
		return Game{}, err
	}

	full, plies := countMoves(movetext)
	if full == 0 || plies == 0 {
		return Game{}, errors.New("pgn: no moves found")
	}

	base, inc := parseTimeControl(headers["TimeControl"])

	return Game{
		FullMoves: full,
		Plies:     plies,
		ECO:       headers["ECO"],
		Duration:  duration(headers),
		MoveTimes: moveTimes(extractClocks(movetext), base, inc),
	}, nil
}

// splitPGN separates the tag-pair header block from the movetext. The two are
// divided by a blank line in a well-formed PGN; input without one is treated as
// bare movetext (headers empty).
func splitPGN(pgn string) (map[string]string, string, error) {
	pgn = strings.TrimSpace(pgn)
	if pgn == "" {
		return nil, "", errors.New("pgn: empty input")
	}

	headers := make(map[string]string)
	movetext := pgn
	if block, rest, found := strings.Cut(pgn, "\n\n"); found {
		for line := range strings.SplitSeq(block, "\n") {
			if m := headerRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				headers[m[1]] = m[2]
			}
		}
		movetext = strings.TrimSpace(rest)
	}
	return headers, movetext, nil
}

// countMoves returns the highest move number (FullMoves) and the number of half-moves
// (plies) in the movetext, ignoring clock/comment blocks and the trailing result token.
func countMoves(movetext string) (full, plies int) {
	movetext = commentRE.ReplaceAllString(movetext, " ")
	for tok := range strings.FieldsSeq(movetext) {
		if isResult(tok) {
			continue
		}
		if m := moveNumRE.FindStringSubmatch(tok); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > full {
				full = n
			}
			continue
		}
		plies++
	}
	return full, plies
}

func isResult(tok string) bool {
	switch tok {
	case "1-0", "0-1", "1/2-1/2", "*":
		return true
	}
	return false
}

// extractClocks pulls every [%clk ...] value from the movetext in ply order.
func extractClocks(movetext string) []time.Duration {
	matches := clkRE.FindAllStringSubmatch(movetext, -1)
	clocks := make([]time.Duration, 0, len(matches))
	for _, m := range matches {
		if d, err := parseClock(m[1]); err == nil {
			clocks = append(clocks, d)
		}
	}
	return clocks
}

// parseClock parses a chess.com clock value in "H:MM:SS" or "H:MM:SS.f" form.
// Seconds are parsed digit-exact (no float rounding) so e.g. "0:00:00.6" == 600ms.
func parseClock(s string) (time.Duration, error) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("pgn: invalid clock %q", s)
	}
	h, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, fmt.Errorf("pgn: invalid clock %q: %w", s, err)
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, fmt.Errorf("pgn: invalid clock %q: %w", s, err)
	}

	secParts := strings.SplitN(parts[2], ".", 2)
	sec, err := strconv.Atoi(secParts[0])
	if err != nil {
		return 0, fmt.Errorf("pgn: invalid clock %q: %w", s, err)
	}

	d := time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec)*time.Second
	if len(secParts) == 2 {
		n, err := strconv.Atoi(secParts[1])
		if err != nil {
			return 0, fmt.Errorf("pgn: invalid clock %q: %w", s, err)
		}
		scale := time.Second
		for range secParts[1] {
			scale /= 10
		}
		d += time.Duration(n) * scale
	}
	return d, nil
}

// parseTimeControl parses a live time control: "1800" -> (30m, 0), "60+1" -> (60s, 1s).
// Non-live formats such as the daily "1/259200" yield (0, 0) and are harmless because
// daily games are filtered out before this package is reached.
func parseTimeControl(s string) (base, inc time.Duration) {
	if s == "" || strings.Contains(s, "/") {
		return 0, 0
	}
	parts := strings.SplitN(s, "+", 2)
	b, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0
	}
	base = time.Duration(b) * time.Second
	if len(parts) == 2 {
		if i, err := strconv.Atoi(parts[1]); err == nil {
			inc = time.Duration(i) * time.Second
		}
	}
	return base, inc
}

// moveTimes converts the remaining-clock readings (in ply order) into per-move thinking
// times: for each side, spent = previousRemaining - currentRemaining + increment, where
// the first move of a side starts from the base time. Returns empty for empty input.
func moveTimes(clocks []time.Duration, base, inc time.Duration) []time.Duration {
	out := make([]time.Duration, len(clocks))
	prev := [2]time.Duration{base, base} // [white, black] remaining before the move
	for i, clk := range clocks {
		side := i % 2
		out[i] = prev[side] - clk + inc
		prev[side] = clk
	}
	return out
}

// duration computes wall-clock game length from the PGN date/time headers, in UTC.
// Returns 0 if any of the required headers is missing or unparseable.
func duration(headers map[string]string) time.Duration {
	start, ok1 := parseInstant(headers["UTCDate"], headers["StartTime"])
	end, ok2 := parseInstant(headers["EndDate"], headers["EndTime"])
	if !ok1 || !ok2 {
		return 0
	}
	return end.Sub(start)
}

func parseInstant(date, tm string) (time.Time, bool) {
	if date == "" || tm == "" {
		return time.Time{}, false
	}
	t, err := time.Parse("2006.01.02 15:04:05", date+" "+tm)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
