package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakePinger lets the handler tests drive both the healthy and unhealthy paths.
type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

func TestHealthzOK(t *testing.T) {
	srv := httptest.NewServer(newHandler(fakePinger{}))
	defer srv.Close()

	body, status := get(t, srv.URL+"/healthz")
	if status != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", status)
	}
	if strings.TrimSpace(body) != "ok" {
		t.Errorf("/healthz body = %q, want \"ok\"", body)
	}
}

func TestHealthzUnavailable(t *testing.T) {
	srv := httptest.NewServer(newHandler(fakePinger{err: errors.New("no connection")}))
	defer srv.Close()

	body, status := get(t, srv.URL+"/healthz")
	if status != http.StatusServiceUnavailable {
		t.Fatalf("/healthz status = %d, want 503", status)
	}
	if !strings.Contains(body, "no connection") {
		t.Errorf("/healthz body = %q, want the ping error", body)
	}
}

func TestRootLandingPage(t *testing.T) {
	srv := httptest.NewServer(newHandler(fakePinger{}))
	defer srv.Close()

	body, status := get(t, srv.URL+"/")
	if status != http.StatusOK {
		t.Fatalf("/ status = %d, want 200", status)
	}
	if !strings.Contains(body, "pawnbase") {
		t.Errorf("landing page missing title; got:\n%s", body)
	}
}

func TestUnknownPath404(t *testing.T) {
	srv := httptest.NewServer(newHandler(fakePinger{}))
	defer srv.Close()

	_, status := get(t, srv.URL+"/nope")
	if status != http.StatusNotFound {
		t.Errorf("/nope status = %d, want 404", status)
	}
}

func get(t *testing.T, url string) (string, int) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b), resp.StatusCode
}
