// Package ingest polls the chess.com public API on a slow schedule and writes
// one normalized row per game per configured player into the store. It reuses
// the chesscom client and pgn parser; the poller fetches, maps games to rows
// (see mapper.go), and upserts.
package ingest

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/mocdaniel/pawnbase/internal/chesscom"
	"github.com/mocdaniel/pawnbase/internal/config"
	"github.com/mocdaniel/pawnbase/internal/pgn"
	"github.com/mocdaniel/pawnbase/internal/store"
)

// Store is the subset of the store the poller needs. Defined here (the
// consumer) so tests can substitute a fake; *store.Pool satisfies it.
type Store interface {
	Upsert(ctx context.Context, rows []store.GameRow) error
}

// Poller fetches each configured user on config.PollInterval and upserts their
// windowed games.
type Poller struct {
	client *chesscom.Client
	store  Store
	cfg    config.Config

	ctryMu    sync.Mutex
	ctryCache map[string]string // lower(opponent) -> country code; process lifetime, negative-cached
}

// NewPoller builds a Poller. The client should already be configured with the
// contact User-Agent and request timeout.
func NewPoller(client *chesscom.Client, st Store, cfg config.Config) *Poller {
	return &Poller{
		client:    client,
		store:     st,
		cfg:       cfg,
		ctryCache: make(map[string]string),
	}
}

// Run polls once immediately, then on every tick of config.PollInterval, until
// ctx is cancelled.
func (p *Poller) Run(ctx context.Context) {
	p.poll(ctx)
	ticker := time.NewTicker(p.cfg.PollInterval.Duration())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.poll(ctx)
		}
	}
}

// poll fetches every configured user serially. Users are isolated: a fetch or
// store failure for one user is logged and never stops the others.
func (p *Poller) poll(ctx context.Context) {
	for _, u := range p.cfg.Users {
		if ctx.Err() != nil {
			return
		}
		p.pollUser(ctx, u)
	}
}

// pollUser fetches the windowed archives for one user, maps each live game to a
// row, and upserts them. Archive failures are non-fatal (RecentGames returns
// the games that succeeded alongside a joined error); a PGN parse failure drops
// only that game's PGN-derived fields, not the whole row.
func (p *Poller) pollUser(ctx context.Context, username string) {
	games, err := p.client.RecentGames(ctx, username, p.cfg.HistoryWindowMonths)
	if err != nil {
		log.Printf("ingest: recent games %q (partial): %v", username, err)
	}

	rows := make([]store.GameRow, 0, len(games))
	for _, g := range games {
		var parsed pgn.Game
		if g.IsLive() {
			if pp, perr := pgn.Parse(g.PGN); perr != nil {
				log.Printf("ingest: parse pgn for game %s: %v", g.URL, perr)
			} else {
				parsed = pp
			}
		}

		row, ok := gameToRow(username, g, parsed, "")
		if !ok {
			continue
		}
		if p.cfg.EnrichOpponentCountry {
			if c := p.lookupCountry(ctx, row.Opponent); c != "" {
				row.OpponentCountry = &c
			}
		}
		rows = append(rows, row)
	}

	if len(rows) == 0 {
		return
	}
	if err := p.store.Upsert(ctx, rows); err != nil {
		log.Printf("ingest: upsert %q: %v", username, err)
	}
}

// lookupCountry returns the opponent's country code, using a process-lifetime
// cache (negative results included, since country never changes) to bound API
// calls. Called serially within the per-user poll.
func (p *Poller) lookupCountry(ctx context.Context, opponent string) string {
	key := strings.ToLower(opponent)
	p.ctryMu.Lock()
	c, ok := p.ctryCache[key]
	p.ctryMu.Unlock()
	if ok {
		return c
	}
	prof, err := p.client.Profile(ctx, opponent)
	c = ""
	if err == nil {
		c = prof.CountryCode()
	}
	p.ctryMu.Lock()
	p.ctryCache[key] = c
	p.ctryMu.Unlock()
	return c
}
