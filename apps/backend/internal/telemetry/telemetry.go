// Package telemetry exposes bounded HTTP and runtime measurements. Metrics are
// served on a separate listener so the public catalog cannot proxy them.
package telemetry

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type Telemetry struct {
	Registry *prometheus.Registry
	requests *prometheus.CounterVec
	inflight *prometheus.GaugeVec
	latency  *prometheus.HistogramVec
	ready    prometheus.Gauge
	checks   *prometheus.CounterVec
	logger   *slog.Logger
}

func New(db *sql.DB, logger *slog.Logger) *Telemetry {
	t := &Telemetry{Registry: prometheus.NewRegistry(), logger: logger,
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "shop_http_requests_total", Help: "Completed HTTP requests by bounded route, method and status."}, []string{"route", "method", "status"}),
		inflight: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "shop_http_in_flight", Help: "Currently executing HTTP requests."}, []string{"route", "method"}),
		latency:  prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "shop_http_request_duration_seconds", Help: "Client-visible HTTP request duration in seconds.", Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 20}}, []string{"route", "method"}),
		ready:    prometheus.NewGauge(prometheus.GaugeOpts{Name: "shop_database_ready", Help: "Last database readiness check succeeded (1) or failed/not yet checked (0)."}),
		checks:   prometheus.NewCounterVec(prometheus.CounterOpts{Name: "shop_database_checks_total", Help: "Database readiness checks by bounded result."}, []string{"result"}),
	}
	t.Registry.MustRegister(t.requests, t.inflight, t.latency, t.ready, t.checks, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	if db != nil {
		t.Registry.MustRegister(collectors.NewDBStatsCollector(db, "shop"))
	}
	return t
}

func (t *Telemetry) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.InstrumentMetricHandler(t.Registry, promhttp.HandlerFor(t.Registry, promhttp.HandlerOpts{Timeout: 5 * time.Second, MaxRequestsInFlight: 2})))
	return mux
}

func (t *Telemetry) CheckReady(check func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		err := check(ctx)
		if err != nil || ctx.Err() != nil {
			t.ready.Set(0)
			t.checks.WithLabelValues("failure").Inc()
		} else {
			t.ready.Set(1)
			t.checks.WithLabelValues("success").Inc()
		}
		return err
	}
}

// Route is intentionally independent of attacker-controlled IDs, query strings,
// ServeMux wildcard matches and unknown paths (the legacy root is a catch-all).
func Route(path string) string {
	switch path {
	case "/", "/health", "/ready", "/themes", "/api/themes",
		"/api/account/recover/email", "/api/account/recover/begin", "/api/account/recover/finish",
		"/api/account/recovery-email", "/api/account/recovery-email/verify", "/api/account/recovery-codes":
		return path
	}
	if strings.HasPrefix(path, "/api/themes/") {
		if strings.HasSuffix(path, "/download") {
			return "/api/themes/{id}/download"
		}
		return "/api/themes/{id}"
	}
	if strings.HasPrefix(path, "/themes/") {
		return "/themes/{id}"
	}
	return "unmatched"
}

func method(value string) string {
	switch value {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE":
		return value
	}
	return "OTHER"
}

func correlationID(r *http.Request, acceptClientID bool) string {
	values := r.Header.Values("X-Request-ID")
	if acceptClientID && len(values) == 1 && len(values[0]) >= 1 && len(values[0]) <= 64 {
		valid := true
		for _, c := range values[0] {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				valid = false
				break
			}
		}
		if valid {
			return values[0]
		}
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		panic("generate request ID")
	}
	return hex.EncodeToString(id[:])
}

type response struct {
	http.ResponseWriter
	status int
}

func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *response) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.ResponseWriter.WriteHeader(status)
	if status >= 200 {
		w.status = status
	}
}
func (w *response) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

// Wrap belongs outside TimeoutHandler to measure the response seen by clients.
func (t *Telemetry) Wrap(next http.Handler, acceptClientID bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		route, verb, id := Route(r.URL.Path), method(r.Method), correlationID(r, acceptClientID)
		w.Header().Set("X-Request-ID", id)
		out := &response{ResponseWriter: w}
		t.inflight.WithLabelValues(route, verb).Inc()
		defer func() {
			panicked := recover()
			if panicked != nil && out.status == 0 {
				out.status = 500
			}
			duration := time.Since(start).Seconds()
			t.inflight.WithLabelValues(route, verb).Dec()
			if out.status == 0 {
				out.status = 200
			}
			t.requests.WithLabelValues(route, verb, strconv.Itoa(out.status)).Inc()
			t.latency.WithLabelValues(route, verb).Observe(duration)
			t.logger.Info("http_request", "request_id", id, "route", route, "method", verb, "status", out.status, "duration_seconds", duration)
			if panicked != nil {
				panic(panicked)
			}
		}()
		next.ServeHTTP(out, r)
	})
}
