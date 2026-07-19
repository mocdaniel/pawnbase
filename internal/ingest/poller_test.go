package ingest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mocdaniel/pawnbase/internal/chesscom"
	"github.com/mocdaniel/pawnbase/internal/config"
	"github.com/mocdaniel/pawnbase/internal/store"
)

// readFixture loads a captured chess.com payload from the repo-root testdata/.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatalf("read fixture %q: %v", name, err)
	}
	return b
}

// fixedClock at 2025-12-20 places the default 3-month window over Oct-Dec 2025,
// so the December archive fixture is in range.
var fixedClock = func() time.Time { return time.Date(2025, 12, 20, 12, 0, 0, 0, time.UTC) }

func testConfig(users ...string) config.Config {
	return config.Config{
		PollInterval:        config.Duration(time.Hour),
		RequestTimeout:      config.Duration(30 * time.Second),
		UserAgent:           "test (me@example.com)",
		HistoryWindowMonths: 3,
		Users:               users,
	}
}

// newTestClient builds a chesscom client pointed at srv with a fixed clock and
// fast backoff.
func newTestClient(srv *httptest.Server, opts ...chesscom.Option) *chesscom.Client {
	base := []chesscom.Option{
		chesscom.WithBaseURL(srv.URL),
		chesscom.WithHTTPClient(srv.Client()),
		chesscom.WithBackoff(time.Millisecond, 5*time.Millisecond),
		chesscom.WithClock(fixedClock),
	}
	return chesscom.New("test (me@example.com)", append(base, opts...)...)
}

// fakeStore records every Upsert and can inject a per-username error. It
// implements ingest.Store, so the poller can be tested without a database.
type fakeStore struct {
	mu    sync.Mutex
	calls [][]store.GameRow
	errs  map[string]error // keyed by lower-cased username of the batch
}

func (f *fakeStore) Upsert(_ context.Context, rows []store.GameRow) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, rows)
	if len(rows) > 0 {
		return f.errs[rows[0].Username]
	}
	return nil
}

func (f *fakeStore) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// erikHandler serves erik's archives (December only) and games. Any other path
// is treated as an opponent profile lookup and returns erik's (US) profile.
func erikHandler(t *testing.T) http.HandlerFunc {
	profile := readFixture(t, "profile.json")
	games := readFixture(t, "games_2025_12.json")
	archives := []byte(`{"archives":["https://api.chess.com/pub/player/erik/games/2025/12"]}`)
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/player/erik/games/archives":
			_, _ = w.Write(archives)
		case "/player/erik/games/2025/12":
			_, _ = w.Write(games)
		default:
			_, _ = w.Write(profile) // opponent-country lookup
		}
	}
}

func TestPollUserHappyPath(t *testing.T) {
	srv := httptest.NewServer(erikHandler(t))
	defer srv.Close()

	fs := &fakeStore{}
	p := NewPoller(newTestClient(srv), fs, testConfig("erik"))
	p.poll(context.Background())

	if fs.callCount() != 1 {
		t.Fatalf("Upsert calls = %d, want 1", fs.callCount())
	}
	rows := fs.calls[0]
	if len(rows) != 35 {
		t.Fatalf("rows = %d, want 35 live games", len(rows))
	}

	// Every row is a live class, POV is lower-cased erik, no country (enrichment off).
	accuracy := 0
	for _, r := range rows {
		if r.Username != "erik" {
			t.Fatalf("row username = %q, want erik", r.Username)
		}
		switch r.TimeClass {
		case "bullet", "blitz", "rapid":
		default:
			t.Fatalf("non-live row leaked: %q", r.TimeClass)
		}
		if r.OpponentCountry != nil {
			t.Errorf("OpponentCountry set with enrichment off: %v", *r.OpponentCountry)
		}
		if r.Accuracy != nil {
			accuracy++
		}
	}
	// 8 bullet + 1 rapid reviewed games in the window carry accuracy.
	if accuracy != 9 {
		t.Errorf("rows with accuracy = %d, want 9", accuracy)
	}
}

func TestPollOpponentCountryEnrichment(t *testing.T) {
	var mu sync.Mutex
	oppCalls := map[string]int{}
	profile := readFixture(t, "profile.json")
	games := readFixture(t, "games_2025_12.json")
	archives := []byte(`{"archives":["https://api.chess.com/pub/player/erik/games/2025/12"]}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/player/erik/games/archives":
			_, _ = w.Write(archives)
		case "/player/erik/games/2025/12":
			_, _ = w.Write(games)
		default:
			mu.Lock()
			oppCalls[r.URL.Path]++
			mu.Unlock()
			_, _ = w.Write(profile)
		}
	}))
	defer srv.Close()

	cfg := testConfig("erik")
	cfg.EnrichOpponentCountry = true
	fs := &fakeStore{}
	p := NewPoller(newTestClient(srv), fs, cfg)
	p.poll(context.Background())

	enriched := 0
	for _, r := range fs.calls[0] {
		if r.OpponentCountry != nil && *r.OpponentCountry == "US" {
			enriched++
		}
	}
	if enriched == 0 {
		t.Errorf("no rows enriched with opponent country")
	}
	for path, n := range oppCalls {
		if n != 1 {
			t.Errorf("opponent %s fetched %d times, want 1 (cache)", path, n)
		}
	}
}

func TestPollPartialWindowNonFatal(t *testing.T) {
	games := readFixture(t, "games_2025_12.json")
	// Two in-window months; November always 500s, December succeeds.
	archives := []byte(`{"archives":[` +
		`"https://api.chess.com/pub/player/erik/games/2025/11",` +
		`"https://api.chess.com/pub/player/erik/games/2025/12"]}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/player/erik/games/archives":
			_, _ = w.Write(archives)
		case "/player/erik/games/2025/12":
			_, _ = w.Write(games)
		case "/player/erik/games/2025/11":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	fs := &fakeStore{}
	p := NewPoller(newTestClient(srv, chesscom.WithMaxRetries(1)), fs, testConfig("erik"))
	p.poll(context.Background())

	if fs.callCount() != 1 {
		t.Fatalf("Upsert calls = %d, want 1 (December still upserted)", fs.callCount())
	}
	if len(fs.calls[0]) != 35 {
		t.Errorf("rows = %d, want 35 (December aggregated despite November 500)", len(fs.calls[0]))
	}
}

// syntheticHandler serves, for each named user, one in-window live bullet game
// they won (PGN is intentionally junk — gameToRow still emits the row).
func syntheticHandler(t *testing.T, users ...string) http.HandlerFunc {
	end := time.Date(2025, 12, 10, 12, 0, 0, 0, time.UTC).Unix()
	return func(w http.ResponseWriter, r *http.Request) {
		for _, u := range users {
			switch r.URL.Path {
			case "/player/" + u + "/games/archives":
				_, _ = fmt.Fprintf(w, `{"archives":["%s/player/%s/games/2025/12"]}`, "https://api.chess.com/pub", u)
				return
			case "/player/" + u + "/games/2025/12":
				_, _ = fmt.Fprintf(w, `{"games":[{"url":"https://chess.com/g/%s","time_class":"bullet","time_control":"60","rated":true,"end_time":%d,"pgn":"x","white":{"username":"%s","result":"win","rating":1500},"black":{"username":"opp","result":"resigned","rating":1490}}]}`, u, end, u)
				return
			}
		}
		t.Errorf("unexpected path %q", r.URL.Path)
	}
}

func TestPollStoreErrorIsolation(t *testing.T) {
	srv := httptest.NewServer(syntheticHandler(t, "alice", "bob"))
	defer srv.Close()

	fs := &fakeStore{errs: map[string]error{"alice": errors.New("db down")}}
	p := NewPoller(newTestClient(srv), fs, testConfig("alice", "bob"))
	p.poll(context.Background())

	// alice's Upsert fails, but bob's must still be attempted.
	if fs.callCount() != 2 {
		t.Fatalf("Upsert calls = %d, want 2 (bob runs despite alice's store error)", fs.callCount())
	}
}

func TestPollNotFoundIsolation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/player/erik/games/archives":
			_, _ = fmt.Fprint(w, `{"archives":["https://api.chess.com/pub/player/erik/games/2025/12"]}`)
		case "/player/erik/games/2025/12":
			end := time.Date(2025, 12, 10, 12, 0, 0, 0, time.UTC).Unix()
			_, _ = fmt.Fprintf(w, `{"games":[{"url":"https://chess.com/g/e","time_class":"bullet","time_control":"60","rated":true,"end_time":%d,"pgn":"x","white":{"username":"erik","result":"win","rating":1500},"black":{"username":"opp","result":"resigned","rating":1490}}]}`, end)
		case "/player/ghost/games/archives":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
		}
	}))
	defer srv.Close()

	fs := &fakeStore{}
	p := NewPoller(newTestClient(srv), fs, testConfig("erik", "ghost"))
	p.poll(context.Background())

	// ghost has no archives (404) → no rows → no Upsert; erik still upserted.
	if fs.callCount() != 1 {
		t.Fatalf("Upsert calls = %d, want 1 (erik survives ghost's 404)", fs.callCount())
	}
	if len(fs.calls[0]) != 1 || fs.calls[0][0].Username != "erik" {
		t.Errorf("expected one erik row, got %+v", fs.calls[0])
	}
}

func TestClassifyResult(t *testing.T) {
	tests := map[string]string{
		"win":                "win",
		"agreed":             "draw",
		"repetition":         "draw",
		"stalemate":          "draw",
		"insufficient":       "draw",
		"50move":             "draw",
		"timevsinsufficient": "draw",
		"resigned":           "loss",
		"checkmated":         "loss",
		"timeout":            "loss",
		"abandoned":          "loss",
		"lose":               "loss",
		"":                   "loss",
	}
	for in, want := range tests {
		if got := classifyResult(in); got != want {
			t.Errorf("classifyResult(%q) = %q, want %q", in, got, want)
		}
	}
}
