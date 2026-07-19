package chesscom

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRecentGamesWindow(t *testing.T) {
	archives := readFixture(t, "archives.json")
	var fetched []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/games/archives"):
			w.Write(archives)
		default:
			// /player/erik/games/YYYY/MM — echo the month back as one game's url.
			parts := strings.Split(r.URL.Path, "/")
			ym := parts[len(parts)-2] + "/" + parts[len(parts)-1]
			fetched = append(fetched, ym)
			fmt.Fprintf(w, `{"games":[{"url":%q,"time_class":"bullet"}]}`, ym)
		}
	}))
	defer srv.Close()

	clock := func() time.Time { return time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC) }
	c := testClient(srv, WithClock(clock))

	games, err := c.RecentGames(context.Background(), "erik", 3)
	if err != nil {
		t.Fatalf("RecentGames: %v", err)
	}

	wantMonths := []string{"2026/05", "2026/06", "2026/07"}
	if strings.Join(fetched, ",") != strings.Join(wantMonths, ",") {
		t.Errorf("fetched months = %v, want %v", fetched, wantMonths)
	}
	// Games are concatenated in chronological order (one per month here).
	if len(games) != 3 {
		t.Fatalf("len(games) = %d, want 3", len(games))
	}
	for i, ym := range wantMonths {
		if games[i].URL != ym {
			t.Errorf("games[%d].URL = %q, want %q", i, games[i].URL, ym)
		}
	}
}

func TestRecentGamesPartialOnFailure(t *testing.T) {
	archives := readFixture(t, "archives.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/games/archives"):
			w.Write(archives)
		case strings.HasSuffix(r.URL.Path, "/2026/06"):
			w.WriteHeader(http.StatusNotFound) // one month fails
		default:
			parts := strings.Split(r.URL.Path, "/")
			ym := parts[len(parts)-2] + "/" + parts[len(parts)-1]
			fmt.Fprintf(w, `{"games":[{"url":%q,"time_class":"bullet"}]}`, ym)
		}
	}))
	defer srv.Close()

	clock := func() time.Time { return time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC) }
	c := testClient(srv, WithClock(clock))

	games, err := c.RecentGames(context.Background(), "erik", 3)
	if err == nil {
		t.Fatal("want error from the failing month, got nil")
	}
	// The two succeeding months are still returned (graceful degradation).
	if len(games) != 2 {
		t.Errorf("len(games) = %d, want 2 (partial result)", len(games))
	}
}
