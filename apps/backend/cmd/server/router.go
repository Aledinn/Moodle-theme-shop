//go:build !replica_experiment

package main

import "net/http"

func wrapRouter(router http.Handler) http.Handler { return router }
