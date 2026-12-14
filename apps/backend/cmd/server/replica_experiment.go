//go:build replica_experiment

package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"
)

func wrapRouter(router http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /api/replica-experiment/drain", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.Info("replica experiment drain started")
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			fmt.Fprintln(w, os.Getenv("HOSTNAME"))
		case <-r.Context().Done():
		}
	}))
	mux.Handle("/", router)
	return mux
}
