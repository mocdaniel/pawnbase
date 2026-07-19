package chesscom

import (
	"context"
	"errors"
	"time"
)

// RecentGames returns every game in the last `months` monthly archives relative
// to the client clock (inclusive of the current month). It fetches the archive
// list, keeps the in-window months, and concatenates their games chronologically.
//
// Fetches are serial (politeness / 429 avoidance). If one month fails, the games
// from the months that succeeded are still returned alongside a joined error, so
// the poller can degrade gracefully. Games are returned unfiltered; the collector
// filters to live time classes via Game.IsLive.
func (c *Client) RecentGames(ctx context.Context, username string, months int) ([]Game, error) {
	archives, err := c.Archives(ctx, username)
	if err != nil {
		return nil, err
	}

	now := c.now().UTC()
	cutoff := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -(months - 1), 0)

	var (
		games []Game
		errs  []error
	)
	for _, url := range archives.URLs {
		y, m, ok := parseArchiveMonth(url)
		if !ok {
			continue
		}
		first := time.Date(y, time.Month(m), 1, 0, 0, 0, 0, time.UTC)
		if first.Before(cutoff) {
			continue
		}
		monthGames, err := c.GamesForMonth(ctx, username, y, m)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		games = append(games, monthGames...)
	}
	return games, errors.Join(errs...)
}
