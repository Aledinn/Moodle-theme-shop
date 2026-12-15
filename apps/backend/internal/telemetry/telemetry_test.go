package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestBoundedMetricsAndPrivateLogs(t *testing.T) {
	var logs bytes.Buffer
	m := New(nil, slog.New(slog.NewJSONHandler(&logs, nil)))
	h := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }), true)
	for i := 0; i < 100; i++ {
		r := httptest.NewRequest(fmt.Sprintf("CUSTOM%d", i), fmt.Sprintf("/api/themes/secret-%d?credential=hidden", i), strings.NewReader("private-theme"))
		r.Header.Set("Cookie", "session=hidden")
		r.Header.Set("Authorization", "Bearer hidden")
		r.Header.Set("X-Request-ID", "bad value")
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		if id := out.Header().Get("X-Request-ID"); len(id) != 32 {
			t.Fatalf("generated ID %q", id)
		}
	}
	if got := testutil.ToFloat64(m.requests.WithLabelValues("/api/themes/{id}", "OTHER", "404")); got != 100 {
		t.Fatal(got)
	}
	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "shop_http_requests_total" && len(f.Metric) != 1 {
			t.Fatal("unbounded series")
		}
	}
	for _, secret := range []string{"hidden", "private-theme", "secret-", "bad value", "CUSTOM"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("log leaked %s", secret)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["duration_seconds"] == nil {
			t.Fatal("invalid structured log")
		}
	}
	r := httptest.NewRequest("GET", "/health", nil)
	r.Header.Set("X-Request-ID", "fixture-123")
	out := httptest.NewRecorder()
	h.ServeHTTP(out, r)
	if out.Header().Get("X-Request-ID") != "fixture-123" {
		t.Fatal("valid ID not preserved")
	}
	if !strings.Contains(logs.String(), "fixture-123") {
		t.Fatal("ID missing from log")
	}

	private := m.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), false)
	r.Header.Set("X-Request-ID", "private-client-supplied-id")
	out = httptest.NewRecorder()
	private.ServeHTTP(out, r)
	if len(out.Header().Get("X-Request-ID")) != 32 || strings.Contains(logs.String(), "private-client-supplied-id") {
		t.Fatal("production telemetry accepted a client-supplied ID")
	}
}

func TestInFlightAndTimeout(t *testing.T) {
	m := New(nil, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	started, finish := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	h := m.Wrap(http.TimeoutHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(started); <-finish }), 20*time.Millisecond, "timeout"), true)
	out := httptest.NewRecorder()
	go func() { defer close(done); h.ServeHTTP(out, httptest.NewRequest("GET", "/api/themes", nil)) }()
	<-started
	if got := testutil.ToFloat64(m.inflight.WithLabelValues("/api/themes", "GET")); got != 1 {
		t.Fatal(got)
	}
	<-done
	close(finish)
	if out.Code != 503 {
		t.Fatal(out.Code)
	}
	if got := testutil.ToFloat64(m.requests.WithLabelValues("/api/themes", "GET", "503")); got != 1 {
		t.Fatal(got)
	}
	if got := testutil.ToFloat64(m.inflight.WithLabelValues("/api/themes", "GET")); got != 0 {
		t.Fatal(got)
	}
	metrics := httptest.NewRecorder()
	m.Handler().ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
	if metrics.Code != 200 || !strings.Contains(metrics.Body.String(), "shop_http_request_duration_seconds_bucket") || !strings.Contains(metrics.Body.String(), "go_goroutines") {
		t.Fatal("missing exposition")
	}
}

func TestReadinessAndRouteBounds(t *testing.T) {
	m := New(nil, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	errDB := errors.New("offline")
	if m.CheckReady(func(context.Context) error { return errDB })(context.Background()) != errDB {
		t.Fatal("error lost")
	}
	if testutil.ToFloat64(m.ready) != 0 || testutil.ToFloat64(m.checks.WithLabelValues("failure")) != 1 {
		t.Fatal("missing failure")
	}
	m.CheckReady(func(context.Context) error { return nil })(context.Background())
	if testutil.ToFloat64(m.ready) != 1 {
		t.Fatal("missing recovery")
	}
	for path, want := range map[string]string{"/arbitrary-user-content": "unmatched", "/themes/123": "/themes/{id}", "/api/themes/123/download": "/api/themes/{id}/download"} {
		if Route(path) != want {
			t.Fatal(path)
		}
	}
}
