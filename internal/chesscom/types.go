// Package chesscom is a thin client for the chess.com public API
// (https://api.chess.com/pub): the player's country and monthly game archives
// (which carry the per-game ratings). It fetches politely (contact User-Agent,
// gzip, conditional requests), retries transient errors and 429, and
// distinguishes a real 404 (ErrNotFound) from transient internal errors.
//
// Scope: the exporter is live-mode only. Daily/chess960 modes, Puzzle Rush,
// Tactics, and FIDE are out of scope and are not modelled here — only the
// profile's country and live games from the archives are kept.
package chesscom

import (
	"path"
	"strconv"
	"strings"
)

// Profile holds the only field the exporter consumes from /player/{username}:
// the country URL (used for the player-country label and opponent-country
// enrichment). Everything else in the payload is intentionally not modelled.
type Profile struct {
	Username string `json:"username"`
	Country  string `json:"country"` // URL, e.g. https://api.chess.com/pub/country/US
}

// CountryCode returns the trailing slug of the country URL ("US"), or "" if empty.
func (p Profile) CountryCode() string {
	if p.Country == "" {
		return ""
	}
	return path.Base(p.Country)
}

// Game is a single finished game from /player/{username}/games/{YYYY}/{MM}.
// ECO here is the opening URL; the ECO code comes from the PGN [ECO] header.
// Live games (bullet/blitz/rapid) carry no start_time.
type Game struct {
	URL          string      `json:"url"`
	PGN          string      `json:"pgn"`
	TimeControl  string      `json:"time_control"`
	TimeClass    string      `json:"time_class"`
	Rules        string      `json:"rules"`
	ECO          string      `json:"eco"` // opening URL, not the ECO code
	EndTime      int64       `json:"end_time"`
	StartTime    int64       `json:"start_time"` // daily only; 0 for live games
	Rated        bool        `json:"rated"`
	TCN          string      `json:"tcn"`
	UUID         string      `json:"uuid"`
	InitialSetup string      `json:"initial_setup"`
	FEN          string      `json:"fen"`
	Match        string      `json:"match"` // team-match URL, empty otherwise
	White        Player      `json:"white"`
	Black        Player      `json:"black"`
	Accuracies   *Accuracies `json:"accuracies,omitempty"` // nil unless a review exists
}

type Player struct {
	Rating   int    `json:"rating"`
	Result   string `json:"result"` // raw: win/resigned/checkmated/timeout/agreed/…
	ID       string `json:"@id"`
	Username string `json:"username"`
	UUID     string `json:"uuid"`
}

type Accuracies struct {
	White float64 `json:"white"`
	Black float64 `json:"black"`
}

// IsLive reports whether the game is one of the in-scope live time classes.
func (g Game) IsLive() bool {
	switch g.TimeClass {
	case "bullet", "blitz", "rapid":
		return true
	}
	return false
}

// monthlyGames is the envelope of a monthly archive page.
type monthlyGames struct {
	Games []Game `json:"games"`
}

// Archives is the list of monthly archive URLs from /games/archives (oldest→newest).
type Archives struct {
	URLs []string `json:"archives"`
}

// parseArchiveMonth extracts the trailing YYYY/MM from a monthly archive URL.
// ok is false if the last two path segments are not numeric.
func parseArchiveMonth(url string) (year, month int, ok bool) {
	url = strings.TrimRight(url, "/")
	parts := strings.Split(url, "/")
	if len(parts) < 2 {
		return 0, 0, false
	}
	y, err := strconv.Atoi(parts[len(parts)-2])
	if err != nil {
		return 0, 0, false
	}
	m, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil || m < 1 || m > 12 {
		return 0, 0, false
	}
	return y, m, true
}
