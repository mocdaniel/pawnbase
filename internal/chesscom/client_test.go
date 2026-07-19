package chesscom

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// testClient builds a Client pointed at srv with fast backoff for retry tests.
func testClient(srv *httptest.Server, opts ...Option) *Client {
	base := []Option{
		WithBaseURL(srv.URL),
		WithHTTPClient(srv.Client()),
		WithBackoff(time.Millisecond, 5*time.Millisecond),
	}
	return New("test-agent", append(base, opts...)...)
}

func TestProfileHappyPath(t *testing.T) {
	body := readFixture(t, "profile.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/player/erik" {
			t.Errorf("path = %q, want /player/erik", r.URL.Path)
		}
		if r.Header.Get("User-Agent") != "test-agent" {
			t.Errorf("User-Agent = %q, want test-agent", r.Header.Get("User-Agent"))
		}
		w.Write(body)
	}))
	defer srv.Close()

	p, err := testClient(srv).Profile(context.Background(), "erik")
	if err != nil {
		t.Fatalf("Profile: %v", err)
	}
	if p.Username != "erik" || p.CountryCode() != "US" {
		t.Errorf("got %+v, want username=erik country=US", p)
	}
}

func TestNewEmptyUserAgentFallsBackToDefault(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("User-Agent")
		w.Write(readFixture(t, "profile.json"))
	}))
	defer srv.Close()

	c := New("", WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	if _, err := c.Profile(context.Background(), "erik"); err != nil {
		t.Fatalf("Profile: %v", err)
	}
	if got != defaultUserAgent {
		t.Errorf("User-Agent = %q, want %q", got, defaultUserAgent)
	}
}

func TestProfileNotFound(t *testing.T) {
	body := readFixture(t, "profile_404.json")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNotFound)
		w.Write(body)
	}))
	defer srv.Close()

	_, err := testClient(srv).Profile(context.Background(), "nobody")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1 (404 must not retry)", calls)
	}
}

func TestTransientRetry(t *testing.T) {
	profile := readFixture(t, "profile.json")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls <= 2 {
			w.Write([]byte(`{"code":0,"message":"internal error"}`))
			return
		}
		w.Write(profile)
	}))
	defer srv.Close()

	p, err := testClient(srv).Profile(context.Background(), "erik")
	if err != nil {
		t.Fatalf("Profile: %v", err)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3 (2 transient + 1 success)", calls)
	}
	if p.Username != "erik" {
		t.Errorf("Username = %q, want erik", p.Username)
	}
}

func TestTransientGivesUp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"code":0,"message":"internal error"}`))
	}))
	defer srv.Close()

	_, err := testClient(srv, WithMaxRetries(2)).Profile(context.Background(), "erik")
	if err == nil {
		t.Fatal("want error after exhausting retries, got nil")
	}
}

func TestRetryAfter429(t *testing.T) {
	body := readFixture(t, "profile.json")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()

	p, err := testClient(srv).Profile(context.Background(), "erik")
	if err != nil {
		t.Fatalf("Profile: %v", err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2 (429 then success)", calls)
	}
	if p.Username != "erik" {
		t.Errorf("Username = %q, want erik", p.Username)
	}
}

func TestCancelledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := testClient(srv).Profile(ctx, "erik")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestGzipDecoding(t *testing.T) {
	body := readFixture(t, "profile.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Errorf("Accept-Encoding = %q, want gzip", r.Header.Get("Accept-Encoding"))
		}
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		_, _ = gz.Write(body)
		_ = gz.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(buf.Bytes())
	}))
	defer srv.Close()

	p, err := testClient(srv).Profile(context.Background(), "erik")
	if err != nil {
		t.Fatalf("Profile: %v", err)
	}
	if p.Username != "erik" {
		t.Errorf("Username = %q, want erik", p.Username)
	}
}

func TestETagConditionalRequests(t *testing.T) {
	body := readFixture(t, "profile.json")
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Write(body)
	}))
	defer srv.Close()

	c := testClient(srv)

	p1, err := c.Profile(context.Background(), "erik")
	if err != nil {
		t.Fatalf("first Profile: %v", err)
	}
	p2, err := c.Profile(context.Background(), "erik")
	if err != nil {
		t.Fatalf("second Profile (304 path): %v", err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
	if p1 != p2 {
		t.Errorf("304 replay differs: %+v vs %+v", p1, p2)
	}
}
