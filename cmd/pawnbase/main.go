// pawnbase ingests chess.com live-mode (rapid/blitz/bullet) games into Postgres,
// one normalized row per game per configured player, so the data can be sliced
// with plain SQL.
//
// It loads a YAML config listing usernames, runs a background poller that fetches
// chess.com's public API on a slow schedule and UPSERTs games, and serves a
// /healthz endpoint for liveness checks.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/mocdaniel/pawnbase/internal/chesscom"
	"github.com/mocdaniel/pawnbase/internal/config"
	"github.com/mocdaniel/pawnbase/internal/ingest"
	"github.com/mocdaniel/pawnbase/internal/store"
)

// Build metadata, overridable at link time via -ldflags "-X main.version=...".
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// listenAddr is the fixed address of the /healthz HTTP server. The port is not
// configurable; remap it on the host (e.g. docker -p) rather than in-process.
const listenAddr = ":8080"

func main() {
	configPath := flag.String("config", "config.yaml", "path to the YAML config file")
	showVersion := flag.Bool("version", false, "print version information and exit")
	flag.Parse()

	if *showVersion {
		fmt.Printf("pawnbase %s (commit %s, built %s)\n", version, commit, date)
		return
	}

	if err := run(*configPath); err != nil {
		log.Fatalf("pawnbase: %v", err)
	}
}

// run loads the config, opens and migrates the database, wires up the poller and
// HTTP server, and blocks until an interrupt/termination signal triggers a
// graceful shutdown.
func run(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Open the pool and fail fast on an unreachable database or bad schema.
	pool, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	pingCtx, cancelPing := context.WithTimeout(ctx, 10*time.Second)
	defer cancelPing()
	if err := pool.Ping(pingCtx); err != nil {
		return fmt.Errorf("connect to database: %w", err)
	}
	if err := pool.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}

	client := chesscom.New(cfg.UserAgent,
		chesscom.WithHTTPClient(&http.Client{Timeout: cfg.RequestTimeout.Duration()}),
	)
	poller := ingest.NewPoller(client, pool, cfg)

	// Poller runs for the process lifetime; the first poll happens synchronously
	// inside Run, so the database is populated shortly after startup.
	go poller.Run(ctx)

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           newHandler(pool),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// Listen up front so a bad address fails fast rather than in the goroutine.
	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen on %q: %w", listenAddr, err)
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Printf("pawnbase %s listening on %s, ingesting %d user(s) every %s",
			version, listenAddr, len(cfg.Users), cfg.PollInterval.Duration())
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	select {
	case <-ctx.Done():
		log.Print("pawnbase: shutdown signal received")
	case err := <-serveErr:
		if err != nil {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	return nil
}

// pinger is the health-check dependency of the HTTP handler (satisfied by
// *store.Pool).
type pinger interface {
	Ping(context.Context) error
}

// newHandler builds the HTTP mux: /healthz (backed by a database ping) and a
// small landing page. Unknown paths return 404.
func newHandler(p pinger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if err := p.Ping(ctx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintf(w, "database unavailable: %v\n", err)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, landingPage)
	})
	return mux
}

const landingPage = `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>pawnbase</title></head>
<body>
<h1>pawnbase</h1>
<p>Ingests chess.com live-mode games into Postgres. Query the data with SQL.</p>
<p><a href="/healthz">Health</a></p>
</body>
</html>
`
