// Package config loads, defaults, and validates pawnbase's YAML configuration:
// the Postgres connection string, poll cadence, HTTP timeout, optional contact
// User-Agent, game-history window, opponent-country enrichment toggle, and the
// set of chess.com usernames to ingest.
package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration that unmarshals from a Go duration string such as
// "1h" or "30s" (YAML has no native duration type).
type Duration time.Duration

// UnmarshalYAML decodes a duration string via time.ParseDuration.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err != nil {
		return fmt.Errorf("config: duration must be a string like \"1h\": %w", err)
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("config: invalid duration %q: %w", s, err)
	}
	*d = Duration(parsed)
	return nil
}

// Duration returns the underlying time.Duration.
func (d Duration) Duration() time.Duration { return time.Duration(d) }

// Config is the exporter's configuration. See config.example.yaml for the field
// documentation and defaults.
type Config struct {
	DatabaseURL           string   `yaml:"database_url"`
	PollInterval          Duration `yaml:"poll_interval"`
	RequestTimeout        Duration `yaml:"request_timeout"`
	UserAgent             string   `yaml:"user_agent"`
	HistoryWindowMonths   int      `yaml:"history_window_months"`
	EnrichOpponentCountry bool     `yaml:"enrich_opponent_country"`
	Users                 []string `yaml:"users"`
}

// Validation sentinels. Callers may match with errors.Is.
var (
	ErrNoUsers         = errors.New("config: at least one user is required")
	ErrNoDatabaseURL   = errors.New("config: database_url (or the DATABASE_URL env var) must be set")
	ErrBadPollInterval = errors.New("config: poll_interval must be positive")
	ErrBadTimeout      = errors.New("config: request_timeout must be positive")
	ErrBadWindow       = errors.New("config: history_window_months must be between 1 and 60")
)

// defaultConfig returns a Config pre-filled with the documented defaults. Parse
// decodes on top of it so that absent YAML keys keep their default.
func defaultConfig() Config {
	return Config{
		PollInterval:          Duration(1 * time.Hour),
		RequestTimeout:        Duration(30 * time.Second),
		HistoryWindowMonths:   3,
		EnrichOpponentCountry: false,
	}
}

// Load reads and parses the config file at path.
func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("config: open %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return Parse(f)
}

// Parse decodes YAML from r on top of the defaults, normalizes the user list,
// and validates the result. Unknown keys are rejected.
func Parse(r io.Reader) (Config, error) {
	cfg := defaultConfig()
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return Config{}, ErrNoUsers // empty document => no users
		}
		return Config{}, fmt.Errorf("config: decode: %w", err)
	}
	// The DSN carries a password, so the DATABASE_URL env var takes precedence
	// over the (committed-example) config file when set.
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		cfg.DatabaseURL = dsn
	}
	cfg.Users = normalizeUsers(cfg.Users)
	if err := cfg.validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// normalizeUsers trims whitespace, drops empties, and dedupes case-insensitively
// while keeping the first-seen casing (that casing becomes the metric label).
func normalizeUsers(users []string) []string {
	seen := make(map[string]bool, len(users))
	out := make([]string, 0, len(users))
	for _, u := range users {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		key := strings.ToLower(u)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, u)
	}
	return out
}

// validate returns the first failing rule as a sentinel error.
func (c Config) validate() error {
	if len(c.Users) == 0 {
		return ErrNoUsers
	}
	if c.DatabaseURL == "" {
		return ErrNoDatabaseURL
	}
	if c.PollInterval.Duration() <= 0 {
		return ErrBadPollInterval
	}
	if c.RequestTimeout.Duration() <= 0 {
		return ErrBadTimeout
	}
	if c.HistoryWindowMonths < 1 || c.HistoryWindowMonths > 60 {
		return ErrBadWindow
	}
	return nil
}
