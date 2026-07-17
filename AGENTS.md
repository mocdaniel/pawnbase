# pawnbase — Development Guide

A chess.com → Postgres ingester that stores **live-mode** (`rapid`/`blitz`/`bullet`) games as
**one normalized row per game per configured player**, so the data can be queried with plain SQL
(Grafana, `psql`, …). This file is the source of truth for how the project is built and should be
kept up to date as the design evolves. (`CLAUDE.md` is a symlink to this file.)

## Goal

Persist chess.com public game data as queryable events. Written in Go. A background poller fetches
chess.com on its own slow schedule and UPSERTs each finished game into a `games` table; a `/healthz`
endpoint reports liveness. 

## What the chess.com public API provides (`https://api.chess.com/pub`, confirmed live)

- **`/player/{username}`** — title, country (URL), `joined`, `last_online`, etc. **In scope: `country` only**, and only for opponent-country enrichment. The configured player's own profile is no longer fetched.
- **`/player/{username}/stats`** — per-mode ratings.
- **`/player/{username}/games/archives`** → monthly URLs; **`/player/{username}/games/{YYYY}/{MM}`** → finished games with `white`/`black` `{username,rating,result}`, `eco` (opening URL — the ECO **code** comes from the PGN `[ECO]` header), `time_class`, `time_control`, `rated`, `end_time`, `accuracies{white,black}` (aggregate %, only when a review exists), and full `pgn`.

### Not available anywhere official (do not attempt via API)

- **Per-move classifications** (brilliant/blunder/…) — premium Game Review feature. We store **aggregate accuracy %** only.
- **Streaks** — not exposed.
- **Opponent country** — not in the game object; requires an extra `/player/{opponent}` lookup per unique opponent. Opt-in, cached, off by default.

## Design decisions

- **Event model, not metrics:** one row per game per configured player, keyed `(username, game_url)`. A game between two configured players yields one row per point of view. `username` is stored lower-cased so a config casing change never duplicates rows.
- **Live-mode only:** `bullet`/`blitz`/`rapid`. Daily/Chess960 are filtered out (`Game.IsLive`) before `internal/pgn` and before row-building — only live games have a continuous clock, so move times and duration are meaningful.
- **Windowed backfill, no deletion:** each poll re-fetches the last `history_window_months` of archives and UPSERTs; rows outside the window are kept, so full history accumulates over time. Default 3 months.
- **Idempotent, late-value-safe UPSERT:** `ON CONFLICT (username, game_url) DO UPDATE`. Fields that can arrive on a later poll — `accuracy` (after a review), `eco` (after a fixed PGN parse), `opponent_country` (after enrichment) — use `COALESCE(EXCLUDED.x, games.x)` so a refetch lacking them never nulls a stored value.
- **Plain Postgres:** No additional modules. The dataset is personal-scale; every target query is fine in vanilla SQL. Timescale can be added by hand later.
- **NULL means unknown, never zero:** `duration_seconds`, `move_count`, `avg_move_seconds`, `accuracy`, `eco`, `opponent_country` are nullable pointers in `GameRow`.

## Approach

A **background poller** fetches (serially, politely) the windowed archives for each configured user
on `poll_interval`, maps each live game to a `store.GameRow` via a pure `gameToRow`, and UPSERTs the
batch. A pgx `Batch` inside a transaction pipelines the rows in one round-trip and makes each user's
write all-or-nothing. Users are isolated: a fetch or store failure for one user is logged and never
stops the others.

The HTTP client sends an optional contact `User-Agent` (generic fallback when unset), requests gzip,
honors `ETag`/`Last-Modified`, and retries transient `{"code":0,...}` errors and 429 with backoff.
A 404 on a user's archives just yields no rows for that user.

## Project structure

```
cmd/pawnbase/main.go            # config load, store Open+Ping+Migrate, start poller, /healthz server
internal/config/config.go       # YAML config + defaults + validation (database_url, DATABASE_URL env)
internal/chesscom/client.go     # HTTP client: UA, gzip, ETag cache, retry/backoff, 404 handling
internal/chesscom/types.go      # structs: Profile (country), Archives, Game, Player, Accuracies
internal/chesscom/archives.go   # list archives, fetch window (last N months)
internal/pgn/pgn.go             # PGN -> Game{FullMoves,Plies,ECO,Duration,MoveTimes}; live games only
internal/store/store.go         # pgx pool: Open/Ping/Migrate/Close/Upsert; GameRow DTO
internal/store/schema.sql       # embedded, idempotent schema (games table + indexes)
internal/ingest/mapper.go       # pure gameToRow + mean + classifyResult
internal/ingest/poller.go       # background loop; builds rows; opponent-country cache; Store interface
config.example.yaml
go.mod / Dockerfile / docker-compose.yml / README.md
```

Import rule: `GameRow` lives in `store`; `ingest → store`; `store` imports neither. The poller
depends on a consumer-side `ingest.Store` interface (`Upsert`) that `*store.Pool` satisfies, so
tests substitute a fake.

## The `games` table (`internal/store/schema.sql`)

Columns: `username, game_url, end_time, time_class, time_control, rated, color, result,
player_rating, opponent, opponent_rating, opponent_country?, eco?, accuracy?, move_count?,
duration_seconds?, avg_move_seconds?` (`?` = nullable). PK `(username, game_url)`. Indexes:
`(username, time_class, end_time DESC)` for rating curves; partial `(result, opponent_country)` and
`(eco)` for the country/opening group-bys.

## Config (`config.example.yaml`)

```yaml
database_url: ""               # Postgres DSN; DATABASE_URL env overrides it when set (preferred — has a password)
poll_interval: 1h              # keep well above trivial; API caches ~12h
request_timeout: 30s
user_agent: ""                 # optional; falls back to a generic "pawnbase" UA when unset
history_window_months: 3       # months of archives backfilled per poll (1-60)
enrich_opponent_country: false # opt-in; one cached /player lookup per unique opponent
users:
  - erik
  - hikaru
```

## Implementation notes / conventions

- **`gameToRow` is pure** (no I/O, no logging): skip (`ok=false`) when not live, `end_time <= 0`, or neither side matches the user. It reuses `classifyResult`/`drawResults` (only `"win"` is a win; an enumerated set are draws; everything else is a loss). Accuracy is taken by side; `player_rating` is the player's own rating from the game object.
- **Average move time**: `mean` over the player's own plies (White = even indices, Black = odd). A fractional value, hence a float column. Input is never mutated.
- **PGN parse failure is non-fatal**: the poller still emits the row (result/ratings/accuracy survive); PGN-derived columns become NULL. `internal/pgn` is a tiny hand-rolled parser; `MoveTimes` come from `{[%clk ...]}` tags (`spent = prevRemaining - curRemaining + increment`), `Duration` from the date/time headers. Fixtures + table tests in `internal/pgn/testdata/`.
- **Opponent-country enrichment**: process-lifetime `map[lower(opponent)]country` cache (negative results included); fetched serially inside the poll.
- **Migration on startup**: `Migrate` runs the embedded schema under a `pg_advisory_lock` (so concurrent instances serialize) and is idempotent — safe to run every boot.
- **Graceful degradation**: RecentGames returns partial games + a joined error on month failures; the poller ingests what it got. A store error for one user is logged, not fatal.

## Verification

1. `go build ./...`, `go vet ./...`, `golangci-lint run`.
2. **Unit tests** (no DB): `gameToRow`/`mean` against `testdata/games_2025_12.json` (35 live rows, 9 with accuracy), poller with a fake store (one Upsert per user; store-error and 404 isolation), config validation.
3. **Store integration** (`internal/store`, gated on `TEST_DATABASE_URL`): Migrate is re-runnable; UPSERT round-trips; conflict updates (not duplicates); `COALESCE` preserves late values.
4. **End-to-end smoke:** `docker compose up -d postgres`, run pawnbase with `DATABASE_URL` + a config listing `erik` (and `enrich_opponent_country: true`), wait one poll, then in `psql` confirm rows exist and the four target queries (countries beaten / rating curve / win-rate per opening / games per weekday — see README) return data. Re-run a poll and confirm the row count is stable (idempotent).
5. `curl -s localhost:8080/healthz` → `ok`; stop Postgres → `503`.
