package chesscom

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// defaultBaseURL is the chess.com public API root.
const defaultBaseURL = "https://api.chess.com/pub"

// defaultUserAgent is sent when the config leaves user_agent unset. It
// identifies the software but carries no contact information; chess.com asks
// automated clients to add a contact (email or URL) so set user_agent in the
// config to do that.
const defaultUserAgent = "pawnbase (https://github.com/mocdaniel/pawnbase)"

// ErrNotFound is returned when the API responds 404 for a username. The poller
// uses it to mark that single user down without failing the others.
var ErrNotFound = errors.New("chesscom: user not found")

// Client is a polite, caching client for the chess.com public API.
type Client struct {
	baseURL    string
	userAgent  string
	httpClient *http.Client
	maxRetries int
	baseDelay  time.Duration
	maxDelay   time.Duration
	now        func() time.Time

	mu    sync.Mutex
	cache map[string]cachedResponse // keyed by full request URL
}

type cachedResponse struct {
	etag         string
	lastModified string
	body         []byte
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient injects the underlying *http.Client (tests point it at an
// httptest server; production supplies the request timeout here).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.httpClient = h } }

// WithBaseURL overrides the API root (default https://api.chess.com/pub).
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = strings.TrimRight(u, "/") } }

// WithMaxRetries sets how many times a transient failure is retried (default 3).
func WithMaxRetries(n int) Option { return func(c *Client) { c.maxRetries = n } }

// WithBackoff sets the base and maximum retry delay (default 500ms / 30s).
func WithBackoff(base, max time.Duration) Option {
	return func(c *Client) { c.baseDelay, c.maxDelay = base, max }
}

// WithClock overrides the clock (deterministic archive windows / Retry-After in tests).
func WithClock(now func() time.Time) Option { return func(c *Client) { c.now = now } }

// New builds a Client with sensible defaults. userAgent is optional; an empty
// value falls back to defaultUserAgent (no contact info).
func New(userAgent string, opts ...Option) *Client {
	if userAgent == "" {
		userAgent = defaultUserAgent
	}
	c := &Client{
		baseURL:    defaultBaseURL,
		userAgent:  userAgent,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		maxRetries: 3,
		baseDelay:  500 * time.Millisecond,
		maxDelay:   30 * time.Second,
		now:        time.Now,
		cache:      make(map[string]cachedResponse),
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Profile fetches /player/{username}. Returns ErrNotFound for an unknown user.
func (c *Client) Profile(ctx context.Context, username string) (Profile, error) {
	body, err := c.do(ctx, "profile", c.baseURL+"/player/"+username)
	if err != nil {
		return Profile{}, err
	}
	var p Profile
	if err := json.Unmarshal(body, &p); err != nil {
		return Profile{}, fmt.Errorf("chesscom: decode profile: %w", err)
	}
	return p, nil
}

// Archives fetches the list of monthly archive URLs.
func (c *Client) Archives(ctx context.Context, username string) (Archives, error) {
	body, err := c.do(ctx, "archives", c.baseURL+"/player/"+username+"/games/archives")
	if err != nil {
		return Archives{}, err
	}
	var a Archives
	if err := json.Unmarshal(body, &a); err != nil {
		return Archives{}, fmt.Errorf("chesscom: decode archives: %w", err)
	}
	return a, nil
}

// GamesForMonth fetches the finished games in a single monthly archive.
func (c *Client) GamesForMonth(ctx context.Context, username string, year, month int) ([]Game, error) {
	url := fmt.Sprintf("%s/player/%s/games/%04d/%02d", c.baseURL, username, year, month)
	body, err := c.do(ctx, "games", url)
	if err != nil {
		return nil, err
	}
	var mg monthlyGames
	if err := json.Unmarshal(body, &mg); err != nil {
		return nil, fmt.Errorf("chesscom: decode games: %w", err)
	}
	return mg.Games, nil
}

// retriableError marks a transient failure worth retrying, optionally carrying a
// server-suggested delay (from Retry-After).
type retriableError struct {
	err        error
	retryAfter time.Duration
}

func (e *retriableError) Error() string { return e.err.Error() }
func (e *retriableError) Unwrap() error { return e.err }

// do performs a GET with conditional caching and bounded retry/backoff. It
// returns the (possibly cached) response body. ErrNotFound and other permanent
// failures are returned immediately; transient failures are retried.
func (c *Client) do(ctx context.Context, endpoint, url string) ([]byte, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		body, err := c.roundTrip(ctx, endpoint, url)
		if err == nil {
			return body, nil
		}
		var re *retriableError
		if !errors.As(err, &re) {
			return nil, err // permanent (incl. ErrNotFound and context errors)
		}
		lastErr = err
		if attempt >= c.maxRetries {
			return nil, fmt.Errorf("chesscom: %s: giving up after %d attempts: %w",
				endpoint, attempt+1, lastErr)
		}
		delay := re.retryAfter
		if delay <= 0 {
			delay = c.backoff(attempt)
		}
		if delay > c.maxDelay {
			delay = c.maxDelay
		}
		if err := sleepCtx(ctx, delay); err != nil {
			return nil, err
		}
	}
}

// roundTrip issues one request and classifies the response. A returned
// *retriableError signals the caller may retry.
func (c *Client) roundTrip(ctx context.Context, endpoint, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept-Encoding", "gzip")

	c.mu.Lock()
	cached, hasCached := c.cache[url]
	c.mu.Unlock()
	if hasCached {
		if cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
		if cached.lastModified != "" {
			req.Header.Set("If-Modified-Since", cached.lastModified)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &retriableError{err: fmt.Errorf("chesscom: %s: %w", endpoint, err)}
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusNotModified:
		if hasCached {
			return cached.body, nil
		}
		return nil, &retriableError{err: fmt.Errorf("chesscom: %s: 304 without cached body", endpoint)}

	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound

	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, &retriableError{
			err:        fmt.Errorf("chesscom: %s: rate limited (429)", endpoint),
			retryAfter: parseRetryAfter(resp.Header.Get("Retry-After"), c.now),
		}

	case resp.StatusCode >= 500:
		return nil, &retriableError{err: fmt.Errorf("chesscom: %s: server error %d", endpoint, resp.StatusCode)}

	case resp.StatusCode == http.StatusOK:
		body, err := readBody(resp)
		if err != nil {
			return nil, &retriableError{err: fmt.Errorf("chesscom: %s: read body: %w", endpoint, err)}
		}
		if isTransientEnvelope(body) {
			return nil, &retriableError{err: fmt.Errorf("chesscom: %s: transient internal error", endpoint)}
		}
		c.mu.Lock()
		c.cache[url] = cachedResponse{
			etag:         resp.Header.Get("ETag"),
			lastModified: resp.Header.Get("Last-Modified"),
			body:         body,
		}
		c.mu.Unlock()
		return body, nil

	default:
		return nil, fmt.Errorf("chesscom: %s: unexpected status %d", endpoint, resp.StatusCode)
	}
}

// backoff returns the exponential-with-full-jitter delay for a retry attempt.
func (c *Client) backoff(attempt int) time.Duration {
	d := c.baseDelay << attempt
	if d <= 0 || d > c.maxDelay { // overflow or past the cap
		d = c.maxDelay
	}
	if d <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(d)))
}

// readBody reads the response body, transparently gunzipping when the server
// sent Content-Encoding: gzip (Go's transport won't auto-decompress because we
// set Accept-Encoding ourselves).
func readBody(resp *http.Response) ([]byte, error) {
	var r io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return nil, err
		}
		defer func() { _ = gz.Close() }()
		r = gz
	}
	return io.ReadAll(r)
}

// isTransientEnvelope reports whether a 200 body is actually chess.com's
// transient internal-error envelope ({"code":0,"message":"…"}). Real payloads
// carry no top-level "code" key, so a present code + message is the signal.
func isTransientEnvelope(body []byte) bool {
	var e struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		return false
	}
	return e.Code != nil && e.Message != ""
}

// parseRetryAfter interprets a Retry-After header value (delta-seconds or
// HTTP-date). Returns 0 when absent or unparseable.
func parseRetryAfter(h string, now func() time.Time) time.Duration {
	if h == "" {
		return 0
	}
	if secs, err := strconv.Atoi(h); err == nil {
		if secs < 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(h); err == nil {
		if d := t.Sub(now()); d > 0 {
			return d
		}
	}
	return 0
}

// sleepCtx sleeps for d, returning early with ctx.Err() if the context is done.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
