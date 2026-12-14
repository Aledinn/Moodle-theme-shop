//go:build replica_experiment

package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func wrapRouter(router http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /api/replica-experiment/drain", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		termination, stop := signal.NotifyContext(r.Context(), syscall.SIGTERM)
		defer stop()
		slog.Info("replica experiment drain started")
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{
				"pod": os.Getenv("HOSTNAME"), "terminationObserved": termination.Err() != nil && r.Context().Err() == nil,
			})
		case <-r.Context().Done():
		}
	}))
	mux.Handle("/", router)
	return mux
}
