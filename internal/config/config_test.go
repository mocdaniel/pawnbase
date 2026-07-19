package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validUA = "pawnbase (me@example.com)"

// dbLine is a valid database_url so a config reaches the rule under test rather
// than short-circuiting on ErrNoDatabaseURL.
const dbLine = "database_url: postgres://localhost:5432/pawnbase\n"

func TestParseDefaults(t *testing.T) {
	yaml := dbLine + "user_agent: " + validUA + "\nusers:\n  - erik\n"
	cfg, err := Parse(strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.PollInterval.Duration() != time.Hour {
		t.Errorf("PollInterval = %v, want 1h", cfg.PollInterval.Duration())
	}
	if cfg.RequestTimeout.Duration() != 30*time.Second {
		t.Errorf("RequestTimeout = %v, want 30s", cfg.RequestTimeout.Duration())
	}
	if cfg.HistoryWindowMonths != 3 {
		t.Errorf("HistoryWindowMonths = %d, want 3", cfg.HistoryWindowMonths)
	}
	if cfg.EnrichOpponentCountry {
		t.Errorf("EnrichOpponentCountry = true, want false")
	}
}

func TestParseFullOverride(t *testing.T) {
	yaml := `database_url: postgres://user:pw@db:5432/chess
poll_interval: 2h
request_timeout: 15s
user_agent: bot (https://example.com)
history_window_months: 6
enrich_opponent_country: true
users:
  - erik
  - hikaru
`
	cfg, err := Parse(strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.DatabaseURL != "postgres://user:pw@db:5432/chess" {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
	if cfg.PollInterval.Duration() != 2*time.Hour {
		t.Errorf("PollInterval = %v", cfg.PollInterval.Duration())
	}
	if cfg.RequestTimeout.Duration() != 15*time.Second {
		t.Errorf("RequestTimeout = %v", cfg.RequestTimeout.Duration())
	}
	if cfg.HistoryWindowMonths != 6 {
		t.Errorf("HistoryWindowMonths = %d", cfg.HistoryWindowMonths)
	}
	if !cfg.EnrichOpponentCountry {
		t.Errorf("EnrichOpponentCountry = false, want true")
	}
	if len(cfg.Users) != 2 || cfg.Users[0] != "erik" || cfg.Users[1] != "hikaru" {
		t.Errorf("Users = %v", cfg.Users)
	}
}

// TestDatabaseURLEnvOverride confirms DATABASE_URL wins over the config file.
func TestDatabaseURLEnvOverride(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://env-host/db")
	yaml := dbLine + "users:\n  - erik\n"
	cfg, err := Parse(strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.DatabaseURL != "postgres://env-host/db" {
		t.Errorf("DatabaseURL = %q, want the env value", cfg.DatabaseURL)
	}
}

// TestParseUserAgentOptional confirms user_agent may be omitted entirely; the
// chesscom.Client (not config) supplies a non-identifying fallback.
func TestParseUserAgentOptional(t *testing.T) {
	cfg, err := Parse(strings.NewReader(dbLine + "users:\n  - erik\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if cfg.UserAgent != "" {
		t.Errorf("UserAgent = %q, want empty", cfg.UserAgent)
	}
}

func TestParseBadDuration(t *testing.T) {
	yaml := "poll_interval: \"1 hour\"\nusers:\n  - erik\n"
	_, err := Parse(strings.NewReader(yaml))
	if err == nil || !strings.Contains(err.Error(), "1 hour") {
		t.Fatalf("err = %v, want error mentioning the bad value", err)
	}
}

func TestParseUnknownKey(t *testing.T) {
	yaml := "users:\n  - erik\nbogus: 1\n"
	_, err := Parse(strings.NewReader(yaml))
	if err == nil {
		t.Fatal("want error on unknown key, got nil")
	}
}

func TestParseDedupeUsers(t *testing.T) {
	yaml := dbLine + "users:\n  - Erik\n  - erik\n  - \"  \"\n  - hikaru\n"
	cfg, err := Parse(strings.NewReader(yaml))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(cfg.Users) != 2 || cfg.Users[0] != "Erik" || cfg.Users[1] != "hikaru" {
		t.Errorf("Users = %v, want [Erik hikaru]", cfg.Users)
	}
}

func TestValidation(t *testing.T) {
	// Ensure no ambient DATABASE_URL leaks into the no-DSN case.
	t.Setenv("DATABASE_URL", "")
	tests := []struct {
		name string
		yaml string
		want error
	}{
		{"no users", "users: []\n", ErrNoUsers},
		{"no database", "users: [erik]\n", ErrNoDatabaseURL},
		{"zero poll", dbLine + "poll_interval: 0s\nusers: [erik]\n", ErrBadPollInterval},
		{"zero timeout", dbLine + "request_timeout: 0s\nusers: [erik]\n", ErrBadTimeout},
		{"window low", dbLine + "history_window_months: 0\nusers: [erik]\n", ErrBadWindow},
		{"window high", dbLine + "history_window_months: 999\nusers: [erik]\n", ErrBadWindow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(tt.yaml))
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "does-not-exist.yaml"))
	if err == nil || !strings.Contains(err.Error(), "config: open") {
		t.Fatalf("err = %v, want wrapped open error", err)
	}
}

func TestLoadHappyPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(dbLine+"users: [erik]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Users) != 1 || cfg.Users[0] != "erik" {
		t.Errorf("Users = %v", cfg.Users)
	}
}
