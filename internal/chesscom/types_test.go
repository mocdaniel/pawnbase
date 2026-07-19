package chesscom

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// readFixture loads a captured chess.com API payload from the repo-root testdata/.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return b
}

func TestProfileUnmarshal(t *testing.T) {
	var p Profile
	if err := json.Unmarshal(readFixture(t, "profile.json"), &p); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if p.Username != "erik" {
		t.Errorf("Username = %q, want %q", p.Username, "erik")
	}
	if got := p.CountryCode(); got != "US" {
		t.Errorf("CountryCode() = %q, want %q", got, "US")
	}
}

func TestCountryCode(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"https://api.chess.com/pub/country/US", "US"},
		{"https://api.chess.com/pub/country/DE", "DE"},
		{"", ""},
	}
	for _, tt := range tests {
		p := Profile{Country: tt.in}
		if got := p.CountryCode(); got != tt.want {
			t.Errorf("CountryCode(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestGamesUnmarshal(t *testing.T) {
	var mg monthlyGames
	if err := json.Unmarshal(readFixture(t, "games_2025_12.json"), &mg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(mg.Games) != 52 {
		t.Fatalf("len(Games) = %d, want 52", len(mg.Games))
	}

	var withAcc, live int
	for _, g := range mg.Games {
		if g.Accuracies != nil {
			withAcc++
		}
		if g.IsLive() {
			live++
		}
	}
	if withAcc != 22 {
		t.Errorf("games with accuracies = %d, want 22", withAcc)
	}
	if live != 35 {
		t.Errorf("live games = %d, want 35 (34 bullet + 1 rapid)", live)
	}

	// eco is the opening URL, not the code; raw result string preserved.
	g0 := mg.Games[0]
	if g0.ECO == "" {
		t.Error("Game.ECO (opening URL) should be populated")
	}
	if g0.White.Result == "" {
		t.Error("Game.White.Result should be the raw result string")
	}
}

func TestArchivesUnmarshal(t *testing.T) {
	var a Archives
	if err := json.Unmarshal(readFixture(t, "archives.json"), &a); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(a.URLs) != 229 {
		t.Fatalf("len(URLs) = %d, want 229", len(a.URLs))
	}
	if y, m, ok := parseArchiveMonth(a.URLs[0]); !ok || y != 2007 || m != 7 {
		t.Errorf("first = (%d, %d, %v), want (2007, 7, true)", y, m, ok)
	}
	if y, m, ok := parseArchiveMonth(a.URLs[len(a.URLs)-1]); !ok || y != 2026 || m != 7 {
		t.Errorf("last = (%d, %d, %v), want (2026, 7, true)", y, m, ok)
	}
}

func TestParseArchiveMonth(t *testing.T) {
	tests := []struct {
		in     string
		wantY  int
		wantM  int
		wantOK bool
	}{
		{"https://api.chess.com/pub/player/erik/games/2007/07", 2007, 7, true},
		{"https://api.chess.com/pub/player/erik/games/2026/12", 2026, 12, true},
		{"https://api.chess.com/pub/player/erik/games/notayear/07", 0, 0, false},
		{"garbage", 0, 0, false},
		{"", 0, 0, false},
	}
	for _, tt := range tests {
		y, m, ok := parseArchiveMonth(tt.in)
		if y != tt.wantY || m != tt.wantM || ok != tt.wantOK {
			t.Errorf("parseArchiveMonth(%q) = (%d, %d, %v), want (%d, %d, %v)",
				tt.in, y, m, ok, tt.wantY, tt.wantM, tt.wantOK)
		}
	}
}
