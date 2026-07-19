-- pawnbase schema. Idempotent: safe to run on every startup.
--
-- One row per game per configured player. game_url is globally unique, so the
-- natural key is (username, game_url); the username in the key means a game
-- between two configured players is stored once from each player's point of
-- view. username is always stored lower-cased so a config casing change never
-- produces duplicate rows.
CREATE TABLE IF NOT EXISTS games (
    username            text        NOT NULL,   -- configured player, lower-cased
    game_url            text        NOT NULL,
    end_time            timestamptz NOT NULL,
    time_class          text        NOT NULL,   -- rapid | blitz | bullet
    time_control        text        NOT NULL,
    rated               boolean     NOT NULL,
    color               text        NOT NULL,   -- white | black
    result              text        NOT NULL,   -- win | loss | draw (player POV)
    player_rating       integer     NOT NULL,   -- from the game object: true per-game rating
    opponent            text        NOT NULL,
    opponent_rating     integer     NOT NULL,
    opponent_country    text        NULL,        -- only when enrich_opponent_country is on
    eco                 text        NULL,        -- ECO code from the PGN [ECO] header
    accuracy            real        NULL,        -- player's own; NULL when no review exists
    move_count          integer     NULL,        -- NULL = unknown (absent/unparseable PGN)
    duration_seconds    integer     NULL,        -- NULL = unknown (never 0-means-instant)
    avg_move_seconds    real        NULL,        -- average of the player's own per-ply times
    PRIMARY KEY (username, game_url)
);

-- rating curve: filter username + time_class, order by end_time.
CREATE INDEX IF NOT EXISTS games_user_class_time
    ON games (username, time_class, end_time DESC);

-- countries beaten: filter result, group by opponent_country.
CREATE INDEX IF NOT EXISTS games_result_country
    ON games (result, opponent_country)
    WHERE opponent_country IS NOT NULL;

-- win-rate / accuracy per opening: group by eco.
CREATE INDEX IF NOT EXISTS games_eco
    ON games (eco)
    WHERE eco IS NOT NULL;
